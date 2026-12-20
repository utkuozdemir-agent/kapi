package mcpserver

import (
	"bytes"
	"context"
	"io"
	"net/http"
)

type remoteAddrKey struct{}

func withRemoteAddr(ctx context.Context, addr string) context.Context {
	return context.WithValue(ctx, remoteAddrKey{}, addr)
}

func remoteAddrFromContext(ctx context.Context) string {
	addr, _ := ctx.Value(remoteAddrKey{}).(string)
	if addr == "" {
		return "mcp"
	}

	return "mcp:" + addr
}

// inProcessTransport invokes an http.Handler directly without opening a network socket
// or importing net/http/httptest.
type inProcessTransport struct {
	handler http.Handler
}

func (t inProcessTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	clone := req.Clone(req.Context())
	clone.RemoteAddr = remoteAddrFromContext(req.Context())
	if clone.URL.Path == "" {
		clone.URL.Path = "/"
	}
	clone.RequestURI = clone.URL.RequestURI()

	rw := &bufferedResponseWriter{header: make(http.Header)}
	t.handler.ServeHTTP(rw, clone)

	status := rw.status
	if status == 0 {
		status = http.StatusOK
	}

	return &http.Response{
		StatusCode: status,
		Status:     http.StatusText(status),
		Header:     rw.header.Clone(),
		Body:       io.NopCloser(bytes.NewReader(rw.body.Bytes())),
		Request:    clone,
	}, nil
}

type bufferedResponseWriter struct {
	header http.Header
	body   bytes.Buffer
	status int
}

func (w *bufferedResponseWriter) Header() http.Header {
	return w.header
}

func (w *bufferedResponseWriter) WriteHeader(code int) {
	if w.status == 0 {
		w.status = code
	}
}

func (w *bufferedResponseWriter) Write(p []byte) (int, error) {
	if w.status == 0 {
		w.status = http.StatusOK
	}

	return w.body.Write(p)
}
