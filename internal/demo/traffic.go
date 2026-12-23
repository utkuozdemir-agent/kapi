package demo

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"math/rand/v2"
	"mime/multipart"
	"net/http"
	"time"
)

// liveUser represents a user who sends requests while the demo runs.
type liveUser struct {
	habit     habit
	startsIn  time.Duration
	pauseLow  float64 // seconds between two sessions
	pauseHigh float64
}

// Alice and Bob use the two models which do not fit into memory together, so one of them waits every now and then.
var liveUsers = []liveUser{
	{habit{codingSession, "alice_opencode", nemoChonk, chatCompletions, 1}, 0, 120, 300},
	{habit{chatSession, "bob_open_webui", qwen4, chatCompletions, 1}, 3 * time.Second, 10, 40},
	{habit{codingSession, "david_cline", inkling, chatCompletions, 1}, time.Second, 240, 480},
	{habit{voiceSession, "elena_home_assistant", dory, chatCompletions, 1}, 9 * time.Second, 50, 160},
	{habit{documentSession, "frank_paperless", paddleOCR, chatCompletions, 1}, 16 * time.Second, 90, 240},
	{habit{imageSession, "david_open_webui", flux, "/v1/images/generations", 1}, 40 * time.Second, 240, 600},
	{habit{chatSession, "carol_open_webui", glimmer, chatCompletions, 1}, 75 * time.Second, 300, 600},
}

// StartTraffic sends the requests of the demo users to the passed proxy until the context is done.
func StartTraffic(ctx context.Context, proxy http.Handler) {
	for _, u := range liveUsers {
		go func() {
			rng := rand.New(rand.NewPCG(rand.Uint64(), rand.Uint64())) //nolint:gosec // simulated behavior
			wait(ctx, u.startsIn)
			for ctx.Err() == nil {
				runSession(ctx, proxy, newSession(rng, u.habit))
				wait(ctx, secondsBetween(rng, u.pauseLow, u.pauseHigh))
			}
		}()
	}
}

func runSession(ctx context.Context, proxy http.Handler, s *session) {
	for ctx.Err() == nil {
		req, ok := s.next()
		if !ok {
			return
		}
		if send(ctx, proxy, req) != http.StatusOK {
			return
		}
		wait(ctx, req.pause)
	}
}

func wait(ctx context.Context, d time.Duration) {
	select {
	case <-ctx.Done():
	case <-time.After(d):
	}
}

func send(ctx context.Context, proxy http.Handler, req request) int {
	body, contentType := requestBody(req)
	r, err := http.NewRequestWithContext(ctx, http.MethodPost, req.endpoint, body)
	if err != nil {
		return 0
	}
	r.Header.Set("Content-Type", contentType)
	r.Header.Set("Authorization", "Bearer "+keyPrefix+req.client)

	w := &discardResponse{header: http.Header{}, status: http.StatusOK}
	proxy.ServeHTTP(w, r)

	return w.status
}

func requestBody(req request) (body io.Reader, contentType string) {
	var buf bytes.Buffer
	if req.model == whisper {
		form := multipart.NewWriter(&buf)
		_ = form.WriteField("model", req.model)
		_ = form.Close()

		return &buf, form.FormDataContentType()
	}

	_, _ = fmt.Fprintf(&buf,
		`{"model":%q,"stream":%t,"simulation":{"prompt_tokens":%d,"cached_tokens":%d,"output_tokens":%d}}`,
		req.model, modelByID(req.model).outputTPS > 0, req.promptTokens, req.cachedTokens, req.outputTokens)

	return &buf, "application/json"
}

// discardResponse is an http.ResponseWriter which only keeps the status.
type discardResponse struct {
	header http.Header
	status int
}

func (d *discardResponse) Header() http.Header         { return d.header }
func (d *discardResponse) Write(p []byte) (int, error) { return len(p), nil }
func (d *discardResponse) WriteHeader(status int)      { d.status = status }
func (d *discardResponse) Flush()                      {}
