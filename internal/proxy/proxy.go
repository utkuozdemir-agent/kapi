package proxy

import (
	"bytes"
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"runtime/debug"
	"slices"
	"strings"
	"time"

	"github.com/utkuozdemir/kapi/internal/config"
	"github.com/utkuozdemir/kapi/internal/metrics"
	"github.com/utkuozdemir/kapi/internal/policy"
	"github.com/utkuozdemir/kapi/internal/usage"
)

const (
	retryBackoff       = 250 * time.Millisecond
	streamBufSize      = 32 << 10 // 32 KiB
	modelsMaxBodyBytes = 4 << 20  // 4 MiB
)

type clientEntry struct {
	id          string
	userID      string
	userName    string
	role        config.Role
	key         []byte
	autoReserve bool
}

// Server is the OpenAI-compatible inference reverse proxy served on --proxy-listen.
type Server struct {
	cfg         config.Config
	upstreamURL *url.URL
	httpClient  *http.Client
	engine      *policy.Engine
	metrics     *metrics.Collector
	logger      *slog.Logger
	clients     []clientEntry
}

// New creates a proxy Server.
func New(
	cfg config.Config,
	engine *policy.Engine,
	col *metrics.Collector,
	logger *slog.Logger,
) (*Server, error) {
	u, err := url.Parse(strings.TrimRight(cfg.Upstream.URL, "/"))
	if err != nil {
		return nil, fmt.Errorf("parse upstream url: %w", err)
	}

	if logger == nil {
		logger = slog.Default()
	}

	var transport *http.Transport
	if base, ok := http.DefaultTransport.(*http.Transport); ok {
		transport = base.Clone()
	} else {
		transport = &http.Transport{}
	}
	transport.ResponseHeaderTimeout = cfg.Upstream.HeaderTimeout

	entries := make([]clientEntry, 0, len(cfg.Clients))
	for cid, cl := range cfg.Clients {
		usr := cfg.Users[cl.User]
		entries = append(entries, clientEntry{
			id:          cid,
			userID:      cl.User,
			userName:    usr.Name,
			role:        usr.Role,
			key:         []byte(cl.Key),
			autoReserve: cl.AutoReserve,
		})
	}

	return &Server{
		cfg:         cfg,
		upstreamURL: u,
		httpClient: &http.Client{
			Transport: transport,
			Timeout:   0, // Never cap long streaming responses; per-chunk write deadlines apply.
		},
		engine:  engine,
		metrics: col,
		logger:  logger,
		clients: entries,
	}, nil
}

type statusTrackWriter struct {
	http.ResponseWriter

	wroteHeader bool
}

func (w *statusTrackWriter) WriteHeader(code int) {
	w.wroteHeader = true
	w.ResponseWriter.WriteHeader(code)
}

func (w *statusTrackWriter) Write(p []byte) (int, error) {
	w.wroteHeader = true

	return w.ResponseWriter.Write(p)
}

func (w *statusTrackWriter) Unwrap() http.ResponseWriter {
	return w.ResponseWriter
}

// Handler returns the HTTP handler for --proxy-listen with panic recovery.
func (s *Server) Handler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		tw := &statusTrackWriter{ResponseWriter: w}
		defer func() {
			if rec := recover(); rec != nil {
				if err, ok := rec.(error); ok && errors.Is(err, http.ErrAbortHandler) {
					panic(rec)
				}

				s.logger.Error("panic recovered in proxy handler",
					"method", r.Method,
					"path", r.URL.Path,
					"panic", rec,
					"stack", string(debug.Stack()),
				)

				if !tw.wroteHeader {
					writeOpenAIError(
						tw,
						http.StatusInternalServerError,
						"internal_error",
						"internal server error",
						false,
					)
				}
			}
		}()

		s.serveHTTP(tw, r)
	})
}

func (s *Server) serveHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodGet && r.URL.Path == "/healthz" {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("ok\n"))

		return
	}

	canonicalPath := strings.TrimPrefix(r.URL.Path, "/openai")
	if canonicalPath == "" {
		canonicalPath = "/"
	}

	if !isAllowedRoute(r.Method, canonicalPath) {
		s.logger.Warn("rejected disallowed proxy route", "method", r.Method, "path", r.URL.Path)
		writeOpenAIError(w, http.StatusNotFound, "not_found", "route not allowed", false)

		return
	}

	cl, ok := s.authenticate(r)
	if !ok {
		writeOpenAIError(w, http.StatusUnauthorized, "invalid_api_key", "invalid or missing API key", false)

		return
	}

	if r.Method == http.MethodGet && canonicalPath == "/v1/models" {
		s.handleModels(w, r, cl)

		return
	}

	s.handleInference(w, r, cl, usage.Endpoint(canonicalPath))
}

func isAllowedRoute(method, path string) bool {
	if method == http.MethodGet && path == "/v1/models" {
		return true
	}

	if method != http.MethodPost {
		return false
	}

	switch usage.Endpoint(path) {
	case usage.EndpointChatCompletions,
		usage.EndpointResponses,
		usage.EndpointCompletions,
		usage.EndpointEmbeddings,
		usage.EndpointMessages:
		return true
	default:
		return false
	}
}

func (s *Server) authenticate(r *http.Request) (clientEntry, bool) {
	rawKey := extractKey(r)
	if len(rawKey) == 0 {
		return clientEntry{}, false
	}

	for _, cl := range s.clients {
		if subtle.ConstantTimeCompare(rawKey, cl.key) == 1 {
			return cl, true
		}
	}

	return clientEntry{}, false
}

func extractKey(r *http.Request) []byte {
	if auth := r.Header.Get("Authorization"); auth != "" {
		if after, ok := strings.CutPrefix(auth, "Bearer "); ok {
			return []byte(strings.TrimSpace(after))
		}
	}

	if key := strings.TrimSpace(r.Header.Get("X-Api-Key")); key != "" {
		return []byte(key)
	}

	return nil
}

// RefreshModels queries upstream GET /v1/models and updates the policy model catalog.
func (s *Server) RefreshModels(ctx context.Context) ([]string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, s.upstreamURL.String()+"/v1/models", nil)
	if err != nil {
		return nil, err
	}

	if s.cfg.Upstream.APIKey != "" {
		req.Header.Set("Authorization", "Bearer "+s.cfg.Upstream.APIKey)
	}

	resp, err := s.httpClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("upstream /v1/models returned HTTP %d", resp.StatusCode)
	}

	body, err := io.ReadAll(io.LimitReader(resp.Body, modelsMaxBodyBytes))
	if err != nil {
		return nil, err
	}

	ids, err := parseModelIDs(body)
	if err != nil {
		return nil, err
	}

	s.engine.UpdateDiscoveredModels(ids)

	return ids, nil
}

func parseModelIDs(body []byte) ([]string, error) {
	var list struct {
		Data []struct {
			ID string `json:"id"`
		} `json:"data"`
	}

	if err := json.Unmarshal(body, &list); err != nil {
		return nil, err
	}

	ids := make([]string, 0, len(list.Data))
	for _, item := range list.Data {
		if item.ID != "" {
			ids = append(ids, item.ID)
		}
	}

	return ids, nil
}

func (s *Server) handleModels(w http.ResponseWriter, r *http.Request, cl clientEntry) {
	upReq, err := http.NewRequestWithContext(r.Context(), http.MethodGet, s.upstreamURL.String()+"/v1/models", nil)
	if err != nil {
		writeOpenAIError(w, http.StatusBadGateway, "upstream_error", "failed to build upstream request", false)

		return
	}

	if s.cfg.Upstream.APIKey != "" {
		upReq.Header.Set("Authorization", "Bearer "+s.cfg.Upstream.APIKey)
	}

	resp, err := s.httpClient.Do(upReq)
	if err != nil {
		writeOpenAIError(w, http.StatusBadGateway, "upstream_error", "upstream unreachable", false)

		return
	}
	defer func() { _ = resp.Body.Close() }()

	body, err := io.ReadAll(io.LimitReader(resp.Body, modelsMaxBodyBytes))
	if err != nil {
		writeOpenAIError(w, http.StatusBadGateway, "upstream_error", "failed reading upstream models", false)

		return
	}

	if resp.StatusCode >= 200 && resp.StatusCode < 300 {
		if ids, parseErr := parseModelIDs(body); parseErr == nil {
			s.engine.UpdateDiscoveredModels(ids)
		}

		if cl.role != config.RoleAdmin {
			body = s.filterModelsForUser(cl.userID, body)
		}
	}

	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(resp.StatusCode)
	_, _ = w.Write(body)
}

func (s *Server) filterModelsForUser(userID string, body []byte) []byte {
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(body, &raw); err != nil {
		return body
	}

	var items []json.RawMessage
	if err := json.Unmarshal(raw["data"], &items); err != nil {
		return body
	}

	kept := make([]json.RawMessage, 0, len(items))
	for _, item := range items {
		var meta struct {
			ID string `json:"id"`
		}

		if err := json.Unmarshal(item, &meta); err == nil && s.engine.IsModelAllowedForUser(userID, meta.ID) {
			kept = append(kept, item)
		}
	}

	encoded, err := json.Marshal(kept)
	if err != nil {
		return body
	}

	raw["data"] = encoded

	out, err := json.Marshal(raw)
	if err != nil {
		return body
	}

	return out
}

func (s *Server) handleInference(
	w http.ResponseWriter,
	r *http.Request,
	cl clientEntry,
	endpoint usage.Endpoint,
) {
	startedAt := time.Now()

	limited := http.MaxBytesReader(w, r.Body, s.cfg.Upstream.MaxBodyBytes)
	body, err := io.ReadAll(limited)
	if err != nil {
		if _, ok := errors.AsType[*http.MaxBytesError](err); ok {
			writeOpenAIError(
				w,
				http.StatusRequestEntityTooLarge,
				"request_too_large",
				"request body exceeds limit",
				false,
			)

			return
		}

		writeOpenAIError(w, http.StatusBadRequest, "invalid_request", "failed to read request body", false)

		return
	}

	meta := usage.ExtractRequestMeta(body)
	forwardBody := body

	if s.cfg.Upstream.InjectStreamUsage &&
		meta.Stream &&
		!meta.HasStreamOptions &&
		(endpoint == usage.EndpointChatCompletions || endpoint == usage.EndpointCompletions) {
		forwardBody = usage.SpliceStreamOptions(body)
	}

	deadline := time.Now().Add(s.cfg.Policy.DrainRetryTimeout)

	for {
		reqCtx, cancel := context.WithCancel(r.Context())
		dec, lease := s.engine.Admit(cl.userID, cl.id, meta.Model, cancel)
		if !dec.Allowed {
			cancel()
			s.metrics.RecordDenied(cl.userName, cl.id, meta.Model, dec.Reason)
			s.logger.Info("request denied",
				"user", cl.userName,
				"client", cl.id,
				"model", meta.Model,
				"endpoint", string(endpoint),
				"status", dec.HTTPStatus,
				"reason", dec.Reason,
			)
			writeOpenAIError(
				w,
				dec.HTTPStatus,
				dec.Reason,
				dec.Message,
				dec.HTTPStatus == http.StatusServiceUnavailable,
			)

			return
		}

		resp, upErr := s.doUpstream(reqCtx, r, endpoint, forwardBody)
		if upErr != nil {
			lease.Release()
			cancel()

			status := http.StatusBadGateway
			if errors.Is(upErr, context.Canceled) {
				status = 499
			}

			s.metrics.RecordRequest(
				cl.userName,
				cl.id,
				meta.Model,
				string(endpoint),
				status,
				time.Since(startedAt).Seconds(),
				0,
				false,
				usage.Summary{},
			)
			if !errors.Is(upErr, context.Canceled) {
				writeOpenAIError(w, http.StatusBadGateway, "upstream_error", "upstream request failed", false)
			}

			return
		}

		// Retry configured memory-pressure status (e.g. 507) for auto_reserve clients while other users drain.
		if cl.autoReserve &&
			slices.Contains(s.cfg.Upstream.RetryOnStatus, resp.StatusCode) &&
			s.engine.HasOtherActiveRequests(cl.userID) &&
			time.Now().Before(deadline) {
			_ = resp.Body.Close()
			lease.Release()
			cancel()

			remaining := time.Until(deadline)
			if !s.engine.WaitForDrain(r.Context(), cl.userID, remaining) {
				writeOpenAIError(
					w,
					http.StatusInsufficientStorage,
					"upstream_capacity",
					"upstream capacity busy",
					false,
				)

				return
			}

			select {
			case <-r.Context().Done():
				return
			case <-time.After(retryBackoff):
			}

			continue
		}

		s.relayResponse(w, r, resp, cl, endpoint, meta.Model, startedAt)
		lease.Release()
		cancel()

		return
	}
}

func (s *Server) doUpstream(
	ctx context.Context,
	in *http.Request,
	endpoint usage.Endpoint,
	body []byte,
) (*http.Response, error) {
	target := s.upstreamURL.String() + string(endpoint)
	if in.URL.RawQuery != "" {
		target += "?" + in.URL.RawQuery
	}

	//nolint:gosec // target is pinned to the configured upstream URL plus an allowlisted endpoint path.
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, target, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}

	copyHeaders(req.Header, in.Header)
	req.Header.Del("Authorization")
	req.Header.Del("X-Api-Key")
	req.Header.Del("Content-Length")

	if s.cfg.Upstream.APIKey != "" {
		req.Header.Set("Authorization", "Bearer "+s.cfg.Upstream.APIKey)
	}

	if req.Header.Get("Content-Type") == "" {
		req.Header.Set("Content-Type", "application/json")
	}

	//nolint:gosec // request target is pinned to the configured upstream URL.
	return s.httpClient.Do(req)
}

func (s *Server) relayResponse(
	w http.ResponseWriter,
	_ *http.Request,
	resp *http.Response,
	cl clientEntry,
	endpoint usage.Endpoint,
	model string,
	startedAt time.Time,
) {
	defer func() { _ = resp.Body.Close() }()

	copyHeaders(w.Header(), resp.Header)
	w.WriteHeader(resp.StatusCode)

	ct := strings.ToLower(resp.Header.Get("Content-Type"))
	isSSE := strings.Contains(ct, "text/event-stream")

	if isSSE {
		s.relaySSE(w, resp, cl, endpoint, model, startedAt)
		return
	}

	respBody, _ := io.ReadAll(io.LimitReader(resp.Body, s.cfg.Upstream.MaxBodyBytes))
	_, _ = w.Write(respBody)

	sum := usage.ParseJSONUsage(endpoint, respBody)
	durSec := time.Since(startedAt).Seconds()
	s.metrics.RecordRequest(cl.userName, cl.id, model, string(endpoint), resp.StatusCode, durSec, 0, false, sum)
	if resp.StatusCode >= http.StatusInternalServerError {
		snippet := string(respBody)
		if len(snippet) > 256 {
			snippet = snippet[:256]
		}

		s.logger.Error("upstream returned 5xx response",
			"user", cl.userName,
			"client", cl.id,
			"model", model,
			"endpoint", string(endpoint),
			"status", resp.StatusCode,
			"body_snippet", snippet,
		)
	} else if resp.StatusCode == http.StatusOK && sum.InputTokens == 0 && sum.OutputTokens == 0 {
		s.logger.Warn("completed inference response reported zero tokens",
			"user", cl.userName,
			"client", cl.id,
			"model", model,
			"endpoint", string(endpoint),
			"stream", false,
		)
	}
	s.logger.Info("inference completed",
		"user", cl.userName,
		"client", cl.id,
		"model", model,
		"endpoint", string(endpoint),
		"status", resp.StatusCode,
		"stream", false,
		"input_tokens", sum.InputTokens,
		"cached_tokens", sum.CacheReadTokens,
		"output_tokens", sum.OutputTokens,
		"duration_ms", int64(durSec*1000),
	)
}

func copyHeaders(dst, src http.Header) {
	for k, vals := range src {
		if isHopByHop(k) {
			continue
		}

		for _, v := range vals {
			dst.Add(k, v)
		}
	}
}

func isHopByHop(h string) bool {
	switch strings.ToLower(h) {
	case "connection", "keep-alive", "proxy-authenticate", "proxy-authorization",
		"te", "trailers", "transfer-encoding", "upgrade", "host":
		return true
	default:
		return false
	}
}

func writeOpenAIError(w http.ResponseWriter, status int, code, msg string, noRetry bool) {
	w.Header().Set("Content-Type", "application/json")
	if noRetry {
		w.Header().Set("X-Should-Retry", "false")
	}

	w.WriteHeader(status)

	payload := struct {
		Error struct {
			Message string `json:"message"`
			Type    string `json:"type"`
			Code    string `json:"code"`
		} `json:"error"`
	}{}
	payload.Error.Message = msg
	payload.Error.Type = "access_denied"
	payload.Error.Code = code

	if err := json.NewEncoder(w).Encode(payload); err != nil {
		return
	}
}

func (s *Server) relaySSE(
	w http.ResponseWriter,
	resp *http.Response,
	cl clientEntry,
	endpoint usage.Endpoint,
	model string,
	startedAt time.Time,
) {
	rc := http.NewResponseController(w)
	obs := usage.NewStreamObserver(endpoint, time.Now)
	buf := make([]byte, streamBufSize)

	for {
		n, readErr := resp.Body.Read(buf)
		if n > 0 {
			chunk := buf[:n]
			obs.Feed(chunk)
			_ = rc.SetWriteDeadline(time.Now().Add(s.cfg.Upstream.StreamWriteTimeout))

			if _, writeErr := w.Write(chunk); writeErr != nil {
				break
			}

			_ = rc.Flush()
		}

		if readErr != nil {
			break
		}
	}

	sum := obs.Finish()
	var ttftSec float64
	if !sum.FirstTokenAt.IsZero() && sum.FirstTokenAt.After(startedAt) {
		ttftSec = sum.FirstTokenAt.Sub(startedAt).Seconds()
	}

	durSec := time.Since(startedAt).Seconds()
	s.metrics.RecordRequest(
		cl.userName,
		cl.id,
		model,
		string(endpoint),
		resp.StatusCode,
		durSec,
		ttftSec,
		true,
		sum,
	)
	if resp.StatusCode == http.StatusOK && sum.InputTokens == 0 && sum.OutputTokens == 0 {
		s.logger.Warn("completed inference response reported zero tokens",
			"user", cl.userName,
			"client", cl.id,
			"model", model,
			"endpoint", string(endpoint),
			"stream", true,
		)
	}
	s.logger.Info("inference completed",
		"user", cl.userName,
		"client", cl.id,
		"model", model,
		"endpoint", string(endpoint),
		"status", resp.StatusCode,
		"stream", true,
		"input_tokens", sum.InputTokens,
		"cached_tokens", sum.CacheReadTokens,
		"output_tokens", sum.OutputTokens,
		"ttft_ms", int64(ttftSec*1000),
		"duration_ms", int64(durSec*1000),
	)
}
