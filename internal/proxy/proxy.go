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
	"net"
	"net/http"
	"net/url"
	"os"
	"runtime/debug"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/utkuozdemir/kapi/internal/activity"
	"github.com/utkuozdemir/kapi/internal/config"
	"github.com/utkuozdemir/kapi/internal/metrics"
	"github.com/utkuozdemir/kapi/internal/policy"
	"github.com/utkuozdemir/kapi/internal/usage"
)

const (
	retryBackoff           = 250 * time.Millisecond
	streamBufSize          = 32 << 10 // 32 KiB
	modelsMaxBodyBytes     = 4 << 20  // 4 MiB
	defaultBodyReadTimeout = 30 * time.Second
)

type clientEntry struct {
	id          string
	userID      string
	userName    string
	role        config.Role
	key         []byte
	autoReserve bool
}

// Server is the OpenAI-compatible inference reverse proxy served on --proxy-listen
// and optionally on --trusted-proxy-listen.
type Server struct {
	cfg             config.Config
	upstreamURL     *url.URL
	httpClient      *http.Client
	engine          *policy.Engine
	metrics         *metrics.Collector
	activity        *activity.Store
	logger          *slog.Logger
	clients         []clientEntry
	trustedHeader   string
	identities      map[string]clientEntry
	bodyReadTimeout time.Duration
}

// SetBodyReadTimeout configures the deadline for reading an inference request body.
func (s *Server) SetBodyReadTimeout(d time.Duration) {
	s.bodyReadTimeout = d
}

// New creates a proxy Server.
func New(
	cfg config.Config,
	engine *policy.Engine,
	col *metrics.Collector,
	store *activity.Store,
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
	identities := make(map[string]clientEntry, len(cfg.Clients))
	for cid, cl := range cfg.Clients {
		usr := cfg.Users[cl.User]
		normIdent := strings.ToLower(strings.TrimSpace(cl.Identity))
		entry := clientEntry{
			id:          cid,
			userID:      cl.User,
			userName:    usr.Name,
			role:        usr.Role,
			key:         []byte(strings.TrimSpace(cl.Key)),
			autoReserve: cl.AutoReserve,
		}
		entries = append(entries, entry)
		if normIdent != "" {
			identities[normIdent] = entry
		}
	}

	var trustedHeader string
	if h := strings.TrimSpace(cfg.TrustedHeader); h != "" {
		trustedHeader = http.CanonicalHeaderKey(h)
	}

	return &Server{
		cfg:         cfg,
		upstreamURL: u,
		httpClient: &http.Client{
			Transport: transport,
			Timeout:   0, // Never cap long streaming responses; per-chunk write deadlines apply.
		},
		engine:          engine,
		metrics:         col,
		activity:        store,
		logger:          logger,
		clients:         entries,
		trustedHeader:   trustedHeader,
		identities:      identities,
		bodyReadTimeout: defaultBodyReadTimeout,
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
	return s.wrapPanicRecovery(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.serveHTTP(w, r, activity.ListenerProxy, s.authenticateKeyRequest)
	}))
}

// TrustedHeaderHandler returns the HTTP handler for --trusted-proxy-listen.
// It authenticates strictly via the configured trusted identity header (ignoring
// API keys), blocks cross-origin browser requests, and recovers panics.
func (s *Server) TrustedHeaderHandler() http.Handler {
	inner := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.serveHTTP(w, r, activity.ListenerTrustedProxy, s.authenticateHeaderRequest)
	})

	cop := http.NewCrossOriginProtection()
	cop.SetDenyHandler(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		writeOpenAIError(w, http.StatusForbidden, "forbidden", "cross-origin browser requests are not allowed", false)
	}))

	return s.wrapPanicRecovery(cop.Handler(inner))
}

func (s *Server) wrapPanicRecovery(next http.Handler) http.Handler {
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

		next.ServeHTTP(tw, r)
	})
}

type authFunc func(w http.ResponseWriter, r *http.Request) (clientEntry, bool)

func (s *Server) serveHTTP(w http.ResponseWriter, r *http.Request, listener activity.Listener, auth authFunc) {
	if r.Method == http.MethodGet && r.URL.Path == "/healthz" {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("ok\n"))

		return
	}

	canonicalPath := r.URL.Path
	if after, ok := strings.CutPrefix(canonicalPath, "/openai"); ok {
		canonicalPath = after
		if canonicalPath == "" {
			canonicalPath = "/"
		} else if !strings.HasPrefix(canonicalPath, "/v1/") && canonicalPath != "/v1" {
			canonicalPath = "/v1" + canonicalPath
		}
	}

	if !isAllowedRoute(r.Method, canonicalPath) {
		s.logger.Debug(
			"rejected disallowed proxy route",
			"method", r.Method,
			"path", r.URL.Path,
			"remote", r.RemoteAddr,
		)
		writeOpenAIError(w, http.StatusNotFound, "not_found", "route not allowed", false)

		return
	}

	cl, ok := auth(w, r)
	if !ok {
		return
	}

	if r.Method == http.MethodGet && canonicalPath == "/v1/models" {
		s.handleModels(w, r, cl)

		return
	}

	if r.Method == http.MethodGet && canonicalPath == "/v1/kapi/status" {
		s.handleSelfStatus(w, cl)

		return
	}

	spec, ok := lookupInferenceRoute(r.Method, canonicalPath)
	if !ok {
		writeOpenAIError(w, http.StatusNotFound, "not_found", "route not allowed", false)

		return
	}

	s.handleInference(w, r, cl, listener, spec)
}

func (s *Server) handleSelfStatus(w http.ResponseWriter, cl clientEntry) {
	st := s.engine.StatusForUser(cl.userID, cl.id)
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
	if err := json.NewEncoder(w).Encode(st); err != nil {
		s.logger.Warn("write self-status response failed", "error", err)
	}
}

func (s *Server) authenticateKeyRequest(w http.ResponseWriter, r *http.Request) (clientEntry, bool) {
	cl, ok := s.authenticate(r)
	if !ok {
		reason := "missing_api_key"
		if len(extractKey(r)) > 0 {
			reason = "invalid_api_key"
		}

		s.logger.Warn("rejected API key proxy request",
			"reason", reason,
			"method", r.Method,
			"path", r.URL.Path,
			"remote", r.RemoteAddr,
		)

		if s.metrics != nil {
			s.metrics.RecordAuthRejected(string(activity.ListenerProxy), reason)
		}

		writeOpenAIError(w, http.StatusUnauthorized, "invalid_api_key", "invalid or missing API key", false)

		return clientEntry{}, false
	}

	return cl, true
}

func (s *Server) authenticateHeaderRequest(w http.ResponseWriter, r *http.Request) (clientEntry, bool) {
	cl, reason, received, ok := s.authenticateHeader(r)
	if !ok {
		s.logger.Warn("rejected trusted-header proxy request",
			"reason", reason,
			"header", s.trustedHeader,
			"identity", received,
			"method", r.Method,
			"path", r.URL.Path,
			"remote", r.RemoteAddr,
		)

		if s.metrics != nil {
			s.metrics.RecordAuthRejected(string(activity.ListenerTrustedProxy), reason)
		}

		writeOpenAIError(w, http.StatusUnauthorized, "invalid_api_key", "invalid or missing credentials", false)

		return clientEntry{}, false
	}

	return cl, true
}

func (s *Server) authenticate(r *http.Request) (clientEntry, bool) {
	rawKey := extractKey(r)
	if len(rawKey) == 0 {
		return clientEntry{}, false
	}

	for _, cl := range s.clients {
		if len(cl.key) == 0 {
			continue
		}

		if subtle.ConstantTimeCompare(rawKey, cl.key) == 1 {
			return cl, true
		}
	}

	return clientEntry{}, false
}

func (s *Server) authenticateHeader(r *http.Request) (clientEntry, string, string, bool) {
	if s.trustedHeader == "" {
		return clientEntry{}, "missing_identity_header", "", false
	}

	vals := r.Header.Values(s.trustedHeader)
	if len(vals) == 0 {
		return clientEntry{}, "missing_identity_header", "", false
	}

	if len(vals) > 1 {
		return clientEntry{}, "multiple_identity_headers", "", false
	}

	raw := strings.TrimSpace(vals[0])
	if raw == "" {
		return clientEntry{}, "missing_identity_header", "", false
	}

	cl, ok := s.identities[strings.ToLower(raw)]
	if !ok {
		return clientEntry{}, "unknown_identity", raw, false
	}

	return cl, "", "", true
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
		s.engine.RecordUpstreamHealth(false, 0, err.Error())

		return nil, err
	}

	if s.cfg.Upstream.APIKey != "" {
		req.Header.Set("Authorization", "Bearer "+s.cfg.Upstream.APIKey)
	}

	resp, err := s.httpClient.Do(req)
	if err != nil {
		s.engine.RecordUpstreamHealth(false, 0, err.Error())

		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		err = fmt.Errorf("upstream /v1/models returned HTTP %d", resp.StatusCode)
		s.engine.RecordUpstreamHealth(false, 0, err.Error())

		return nil, err
	}

	body, err := io.ReadAll(io.LimitReader(resp.Body, modelsMaxBodyBytes))
	if err != nil {
		s.engine.RecordUpstreamHealth(false, 0, err.Error())

		return nil, err
	}

	models, err := parseDiscoveredModels(body, s.upstreamName(), "")
	if err != nil {
		s.engine.RecordUpstreamHealth(false, 0, err.Error())

		return nil, err
	}

	ids := make([]string, 0, len(models))
	for _, m := range models {
		ids = append(ids, m.ID)
	}

	s.engine.UpdateDiscoveredModelsWithMeta(models)
	s.engine.RecordUpstreamHealth(true, len(ids), "")

	return ids, nil
}

func parseDiscoveredModels(body []byte, upstreamName, defaultKind string) ([]policy.DiscoveredModel, error) {
	var list struct {
		Data []struct {
			ID        string `json:"id"`
			ModelType string `json:"model_type"`
			Type      string `json:"type"`
		} `json:"data"`
	}

	if err := json.Unmarshal(body, &list); err != nil {
		return nil, err
	}

	out := make([]policy.DiscoveredModel, 0, len(list.Data))
	for _, item := range list.Data {
		if item.ID == "" {
			continue
		}

		kind := config.NormalizeModelKind(item.ModelType)
		if kind == "" {
			kind = config.NormalizeModelKind(item.Type)
		}
		if kind == "" {
			kind = config.NormalizeModelKind(defaultKind)
		}

		out = append(out, policy.DiscoveredModel{
			ID:       item.ID,
			Kind:     kind,
			Upstream: upstreamName,
		})
	}

	return out, nil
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
		s.engine.RecordUpstreamHealth(false, 0, err.Error())
		writeOpenAIError(w, http.StatusBadGateway, "upstream_error", "upstream unreachable", false)

		return
	}
	defer func() { _ = resp.Body.Close() }()

	body, err := io.ReadAll(io.LimitReader(resp.Body, modelsMaxBodyBytes))
	if err != nil {
		s.engine.RecordUpstreamHealth(false, 0, err.Error())
		writeOpenAIError(w, http.StatusBadGateway, "upstream_error", "failed reading upstream models", false)

		return
	}

	if resp.StatusCode >= 200 && resp.StatusCode < 300 {
		if models, parseErr := parseDiscoveredModels(body, s.upstreamName(), ""); parseErr == nil {
			s.engine.UpdateDiscoveredModelsWithMeta(models)
			s.engine.RecordUpstreamHealth(true, len(models), "")
		}

		if cl.role != config.RoleAdmin {
			body = s.filterModelsForUser(cl.userID, body)
		}
	} else {
		s.engine.RecordUpstreamHealth(false, 0, fmt.Sprintf("upstream /v1/models returned HTTP %d", resp.StatusCode))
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

func (s *Server) upstreamName() string {
	if s.cfg.Upstream.Name != "" {
		return s.cfg.Upstream.Name
	}

	return "default"
}

func (s *Server) recordRequest(rec activity.Record) {
	if rec.Upstream == "" {
		rec.Upstream = s.upstreamName()
	}

	if rec.Kind == "" {
		rec.Kind = activity.KindForEndpoint(usage.Endpoint(rec.Endpoint))
	}

	if s.activity != nil {
		rec = s.activity.Record(rec)
	}

	if s.engine != nil {
		s.engine.RecordSessionStats(rec.UserID, rec.Model, rec.At, rec.Denied, rec.InputTokens+rec.OutputTokens)
	}

	if s.metrics != nil {
		s.metrics.Record(rec)
	}
}

func (s *Server) handleInference(
	w http.ResponseWriter,
	r *http.Request,
	cl clientEntry,
	listener activity.Listener,
	spec routeSpec,
) {
	startedAt := time.Now()

	rc := http.NewResponseController(w)
	if s.bodyReadTimeout > 0 {
		_ = rc.SetReadDeadline(time.Now().Add(s.bodyReadTimeout))
	}

	limited := http.MaxBytesReader(w, r.Body, s.cfg.Upstream.MaxBodyBytes)
	body, err := io.ReadAll(limited)
	if s.bodyReadTimeout > 0 {
		_ = rc.SetReadDeadline(time.Time{})
	}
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

		var netErr net.Error
		if errors.Is(err, os.ErrDeadlineExceeded) || (errors.As(err, &netErr) && netErr.Timeout()) {
			writeOpenAIError(
				w,
				http.StatusRequestTimeout,
				"request_timeout",
				"request body read timed out",
				false,
			)

			return
		}

		writeOpenAIError(w, http.StatusBadRequest, "invalid_request", "failed to read request body", false)

		return
	}

	meta, metaCode, metaMsg := extractInferenceMeta(spec, r.Header.Get("Content-Type"), body)
	if metaMsg != "" {
		writeOpenAIError(w, http.StatusBadRequest, metaCode, metaMsg, false)

		return
	}

	forwardBody, forwardContentType := s.rewriteInferenceBody(
		spec,
		r.Header.Get("Content-Type"),
		body,
		&meta,
	)

	deadline := time.Now().Add(s.cfg.Policy.DrainRetryTimeout)

	for attempt := range 2 {
		retry := s.runInferenceAttempt(
			w,
			r,
			cl,
			listener,
			spec,
			meta.Model,
			forwardBody,
			forwardContentType,
			startedAt,
			deadline,
			attempt == 0,
		)
		if !retry {
			return
		}
	}
}

func extractInferenceMeta(spec routeSpec, contentType string, body []byte) (usage.RequestMeta, string, string) {
	var (
		meta usage.RequestMeta
		err  error
	)

	invalidMsg := "invalid JSON request body"
	if spec.BodyFormat == bodyFormatMultipart {
		invalidMsg = "invalid multipart request body"
		meta.Model, err = usage.ExtractMultipartModel(contentType, body)
	} else {
		meta, err = usage.ExtractRequestMeta(body)
	}

	if err != nil {
		if errors.Is(err, usage.ErrDuplicateModelKey) {
			return meta, "invalid_request", "duplicate model key in request body"
		}

		return meta, "invalid_request", invalidMsg
	}

	if meta.Model == "" {
		return meta, "missing_model", "model field is required"
	}

	if len(meta.Model) > usage.MaxModelBytes {
		return meta, "invalid_model", "model name exceeds 256 bytes"
	}

	return meta, "", ""
}

func (s *Server) rewriteInferenceBody(
	spec routeSpec,
	contentType string,
	body []byte,
	meta *usage.RequestMeta,
) ([]byte, string) {
	forwardBody := body
	forwardContentType := ""

	for _, prefix := range s.cfg.Upstream.StripModelPrefixes {
		if prefix == "" || !strings.HasPrefix(meta.Model, prefix) {
			continue
		}

		meta.Model = strings.TrimPrefix(meta.Model, prefix)
		if spec.BodyFormat == bodyFormatMultipart {
			if ct, rewritten, err := usage.ReplaceMultipartModel(contentType, forwardBody, meta.Model); err == nil {
				forwardContentType = ct
				forwardBody = rewritten
			}
		} else {
			forwardBody = usage.ReplaceModel(forwardBody, meta.Model)
		}

		break
	}

	if s.cfg.Upstream.InjectStreamUsage &&
		meta.Stream &&
		!meta.HasStreamOptions &&
		spec.AllowStreamSplice {
		forwardBody = usage.SpliceStreamOptions(forwardBody)
	}

	return forwardBody, forwardContentType
}

func (s *Server) runInferenceAttempt(
	w http.ResponseWriter,
	r *http.Request,
	cl clientEntry,
	listener activity.Listener,
	spec routeSpec,
	model string,
	forwardBody []byte,
	forwardContentType string,
	startedAt time.Time,
	deadline time.Time,
	canRetry bool,
) bool {
	endpoint := spec.Endpoint
	reqCtx, cancel := context.WithCancel(r.Context())
	defer cancel()

	dec, lease := s.engine.AdmitWithOptions(
		cl.userID,
		cl.id,
		model,
		cancel,
		policy.AdmitOptions{ExemptConcurrency: spec.ExemptConcurrency},
	)
	if !dec.Allowed {
		s.recordRequest(activity.Record{
			Listener: listener,
			UserID:   cl.userID,
			UserName: cl.userName,
			ClientID: cl.id,
			Model:    model,
			Endpoint: string(endpoint),
			Status:   dec.HTTPStatus,
			Denied:   true,
			Reason:   dec.Reason,
		})
		s.logger.Info("request denied",
			"user", cl.userName,
			"client", cl.id,
			"model", model,
			"endpoint", string(endpoint),
			"status", dec.HTTPStatus,
			"reason", dec.Reason,
		)
		writeRateLimitHeaders(w, dec.ConcurrencyLimit, dec.ConcurrencyAvailable)
		if dec.RetryAfterSeconds > 0 {
			w.Header().Set("Retry-After", strconv.Itoa(dec.RetryAfterSeconds))
		}
		writeOpenAIError(
			w,
			dec.HTTPStatus,
			dec.Reason,
			dec.Message,
			dec.HTTPStatus == http.StatusServiceUnavailable && dec.RetryAfterSeconds == 0,
		)

		return false
	}
	defer lease.Release()

	resp, upErr := s.doUpstream(reqCtx, r, endpoint, forwardBody, forwardContentType)
	if upErr != nil {
		s.handleUpstreamError(w, r, cl, listener, endpoint, model, startedAt, upErr)

		return false
	}

	// Retry configured memory-pressure status (e.g. 507) once for active Auto-Reserve admissions while other users drain.
	if canRetry &&
		lease.AutoReserved() &&
		slices.Contains(s.cfg.Upstream.RetryOnStatus, resp.StatusCode) &&
		s.engine.HasOtherActiveRequests(cl.userID) &&
		time.Now().Before(deadline) {
		_ = resp.Body.Close()
		lease.Release()

		return s.waitForDrainRetry(w, r, cl, listener, endpoint, model, startedAt, deadline)
	}

	s.relayResponse(
		w,
		r,
		resp,
		cl,
		listener,
		spec,
		model,
		startedAt,
		dec.ConcurrencyLimit,
		dec.ConcurrencyAvailable,
	)

	return false
}

func (s *Server) handleUpstreamError(
	w http.ResponseWriter,
	r *http.Request,
	cl clientEntry,
	listener activity.Listener,
	endpoint usage.Endpoint,
	model string,
	startedAt time.Time,
	upErr error,
) {
	status := http.StatusBadGateway
	code := "upstream_error"
	msg := "upstream request failed"
	writeResp := true

	if errors.Is(upErr, context.Canceled) && r.Context().Err() != nil {
		status = 499
		writeResp = false
	} else if errors.Is(upErr, context.Canceled) {
		status = http.StatusServiceUnavailable
		code = "request_aborted"
		msg = "request aborted by admin"
	}

	dur := time.Since(startedAt)
	s.recordRequest(activity.Record{
		Listener: listener,
		UserID:   cl.userID,
		UserName: cl.userName,
		ClientID: cl.id,
		Model:    model,
		Endpoint: string(endpoint),
		Status:   status,
		Reason:   code,
		Duration: dur,
	})
	if writeResp {
		writeOpenAIError(w, status, code, msg, code == "request_aborted")
	}
}

func (s *Server) waitForDrainRetry(
	w http.ResponseWriter,
	r *http.Request,
	cl clientEntry,
	listener activity.Listener,
	endpoint usage.Endpoint,
	model string,
	startedAt time.Time,
	deadline time.Time,
) bool {
	if !s.engine.WaitForDrain(r.Context(), cl.userID, time.Until(deadline)) {
		status := http.StatusInsufficientStorage
		if r.Context().Err() != nil {
			status = 499
		}

		dur := time.Since(startedAt)
		s.recordRequest(activity.Record{
			Listener: listener,
			UserID:   cl.userID,
			UserName: cl.userName,
			ClientID: cl.id,
			Model:    model,
			Endpoint: string(endpoint),
			Status:   status,
			Reason:   "upstream_capacity",
			Duration: dur,
		})
		s.logger.Warn("507 drain wait ended without retry",
			"user", cl.userName,
			"client", cl.id,
			"model", model,
			"status", status,
		)
		if status == http.StatusInsufficientStorage {
			writeOpenAIError(w, http.StatusInsufficientStorage, "upstream_capacity", "upstream capacity busy", false)
		}

		return false
	}

	select {
	case <-r.Context().Done():
		dur := time.Since(startedAt)
		s.recordRequest(activity.Record{
			Listener: listener,
			UserID:   cl.userID,
			UserName: cl.userName,
			ClientID: cl.id,
			Model:    model,
			Endpoint: string(endpoint),
			Status:   499,
			Reason:   "client_canceled",
			Duration: dur,
		})

		return false
	case <-time.After(retryBackoff):
	}

	return true
}

func (s *Server) doUpstream(
	ctx context.Context,
	in *http.Request,
	endpoint usage.Endpoint,
	body []byte,
	contentType string,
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
	req.Header.Del("Cookie")
	if s.trustedHeader != "" {
		req.Header.Del(s.trustedHeader)
	}
	req.Header.Del("Content-Length")
	req.Header.Del("Accept-Encoding")

	if s.cfg.Upstream.APIKey != "" {
		req.Header.Set("Authorization", "Bearer "+s.cfg.Upstream.APIKey)
	}

	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	} else if req.Header.Get("Content-Type") == "" {
		req.Header.Set("Content-Type", "application/json")
	}

	//nolint:gosec // request target is pinned to the configured upstream URL.
	return s.httpClient.Do(req)
}

func (s *Server) relayResponse(
	w http.ResponseWriter,
	r *http.Request,
	resp *http.Response,
	cl clientEntry,
	listener activity.Listener,
	spec routeSpec,
	model string,
	startedAt time.Time,
	concLimit int,
	concAvail int,
) {
	endpoint := spec.Endpoint
	defer func() { _ = resp.Body.Close() }()

	ct := strings.ToLower(resp.Header.Get("Content-Type"))
	isSSE := strings.Contains(ct, "text/event-stream")

	if isSSE {
		copyHeaders(w.Header(), resp.Header)
		writeRateLimitHeaders(w, concLimit, concAvail)
		w.WriteHeader(resp.StatusCode)
		s.relaySSE(w, r, resp, cl, listener, endpoint, model, startedAt)

		return
	}

	respBody, readErr := io.ReadAll(io.LimitReader(resp.Body, s.cfg.Upstream.MaxBodyBytes+1))
	if readErr != nil {
		s.logger.Error("failed reading upstream response body",
			"user", cl.userName,
			"client", cl.id,
			"model", model,
			"endpoint", string(endpoint),
			"error", readErr,
		)
		dur := time.Since(startedAt)
		s.recordRequest(activity.Record{
			Listener: listener,
			UserID:   cl.userID,
			UserName: cl.userName,
			ClientID: cl.id,
			Model:    model,
			Endpoint: string(endpoint),
			Status:   http.StatusBadGateway,
			Reason:   "upstream_error",
			Duration: dur,
		})
		writeOpenAIError(w, http.StatusBadGateway, "upstream_error", "failed reading upstream response", false)

		return
	}

	if int64(len(respBody)) > s.cfg.Upstream.MaxBodyBytes {
		s.logger.Error("upstream response body exceeded max_body_bytes",
			"user", cl.userName,
			"client", cl.id,
			"model", model,
			"endpoint", string(endpoint),
			"limit", s.cfg.Upstream.MaxBodyBytes,
		)
		dur := time.Since(startedAt)
		s.recordRequest(activity.Record{
			Listener: listener,
			UserID:   cl.userID,
			UserName: cl.userName,
			ClientID: cl.id,
			Model:    model,
			Endpoint: string(endpoint),
			Status:   http.StatusBadGateway,
			Reason:   "upstream_response_too_large",
			Duration: dur,
		})
		writeOpenAIError(w, http.StatusBadGateway, "upstream_response_too_large", "upstream response too large", false)

		return
	}

	copyHeaders(w.Header(), resp.Header)
	w.Header().Del("Content-Length")
	writeRateLimitHeaders(w, concLimit, concAvail)
	w.WriteHeader(resp.StatusCode)
	_, _ = w.Write(respBody)

	sum := usage.ParseJSONUsage(endpoint, respBody)
	dur := time.Since(startedAt)
	durSec := dur.Seconds()
	s.recordRequest(activity.Record{
		Listener:        listener,
		UserID:          cl.userID,
		UserName:        cl.userName,
		ClientID:        cl.id,
		Model:           model,
		Endpoint:        string(endpoint),
		Status:          resp.StatusCode,
		Duration:        dur,
		HasUsage:        sum.HasUsage,
		InputTokens:     sum.InputTokens,
		CacheReadTokens: sum.CacheReadTokens,
		OutputTokens:    sum.OutputTokens,
	})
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
	} else if spec.ExpectsTokenUsage && resp.StatusCode == http.StatusOK && sum.InputTokens == 0 && sum.OutputTokens == 0 {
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

func writeRateLimitHeaders(w http.ResponseWriter, limit, avail int) {
	if limit <= 0 {
		return
	}

	w.Header().Set("Ratelimit-Policy", fmt.Sprintf("\"inference\";q=%d;qu=\"concurrent-requests\"", limit))
	w.Header().Set("Ratelimit", fmt.Sprintf("\"inference\";a=%d", max(avail, 0)))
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
	payload.Error.Type = errorTypeForStatus(status, code)
	payload.Error.Code = code

	if err := json.NewEncoder(w).Encode(payload); err != nil {
		return
	}
}

func errorTypeForStatus(status int, code string) string {
	switch status {
	case http.StatusUnauthorized:
		return "authentication_error"
	case http.StatusBadRequest, http.StatusNotFound, http.StatusRequestEntityTooLarge:
		return "invalid_request_error"
	case http.StatusForbidden:
		return "access_denied"
	case http.StatusServiceUnavailable:
		if code == "server_busy" {
			return "server_error"
		}

		return "access_denied"
	default:
		return "server_error"
	}
}

func (s *Server) relaySSE(
	w http.ResponseWriter,
	r *http.Request,
	resp *http.Response,
	cl clientEntry,
	listener activity.Listener,
	endpoint usage.Endpoint,
	model string,
	startedAt time.Time,
) {
	rc := http.NewResponseController(w)
	obs := usage.NewStreamObserver(endpoint, time.Now)
	buf := make([]byte, streamBufSize)

	var (
		upstreamErr error
		writeErr    error
	)
	for {
		n, readErr := resp.Body.Read(buf)
		if n > 0 {
			chunk := buf[:n]
			obs.Feed(chunk)
			_ = rc.SetWriteDeadline(time.Now().Add(s.cfg.Upstream.StreamWriteTimeout))

			if _, wErr := w.Write(chunk); wErr != nil {
				writeErr = wErr

				break
			}

			if fErr := rc.Flush(); fErr != nil && !errors.Is(fErr, http.ErrNotSupported) {
				writeErr = fErr

				break
			}
		}

		if readErr != nil {
			if !errors.Is(readErr, io.EOF) {
				upstreamErr = readErr
			}

			break
		}
	}

	sum := obs.Finish()
	var ttft time.Duration
	if !sum.FirstTokenAt.IsZero() && sum.FirstTokenAt.After(startedAt) {
		ttft = sum.FirstTokenAt.Sub(startedAt)
	}
	ttftSec := ttft.Seconds()

	status, errReason := classifySSEOutcome(resp.StatusCode, r.Context().Err(), writeErr, upstreamErr, sum.StreamError)
	dur := time.Since(startedAt)
	durSec := dur.Seconds()
	s.recordRequest(activity.Record{
		Listener:        listener,
		UserID:          cl.userID,
		UserName:        cl.userName,
		ClientID:        cl.id,
		Model:           model,
		Endpoint:        string(endpoint),
		Stream:          true,
		Status:          status,
		Reason:          errReason,
		Duration:        dur,
		TTFT:            ttft,
		DecodeSeconds:   sum.DecodeSeconds(),
		HasUsage:        sum.HasUsage,
		InputTokens:     sum.InputTokens,
		CacheReadTokens: sum.CacheReadTokens,
		OutputTokens:    sum.OutputTokens,
	})
	if upstreamErr != nil {
		if errReason == "stream_interrupted" {
			s.logger.Error("upstream SSE stream interrupted",
				"user", cl.userName,
				"client", cl.id,
				"model", model,
				"endpoint", string(endpoint),
				"error", upstreamErr,
			)
		}

		panic(http.ErrAbortHandler)
	}
	if sum.StreamError {
		s.logger.Warn("upstream SSE error event",
			"user", cl.userName,
			"client", cl.id,
			"model", model,
			"endpoint", string(endpoint),
			"reason", "upstream_stream_error",
		)
	} else if status == http.StatusOK && sum.InputTokens == 0 && sum.OutputTokens == 0 {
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
		"status", status,
		"stream", true,
		"input_tokens", sum.InputTokens,
		"cached_tokens", sum.CacheReadTokens,
		"output_tokens", sum.OutputTokens,
		"ttft_ms", int64(ttftSec*1000),
		"duration_ms", int64(durSec*1000),
	)
}

func classifySSEOutcome(respStatus int, reqCtxErr, writeErr, upstreamErr error, streamErr bool) (int, string) {
	if reqCtxErr != nil || writeErr != nil {
		return 499, "client_canceled"
	}

	if respStatus == http.StatusOK && streamErr {
		return http.StatusBadGateway, "upstream_stream_error"
	}

	if upstreamErr != nil {
		if errors.Is(upstreamErr, context.Canceled) {
			return http.StatusServiceUnavailable, "request_aborted"
		}

		return http.StatusBadGateway, "stream_interrupted"
	}

	return respStatus, ""
}
