package main

import (
	"context"
	"io"
	"net"
	"net/http"
	"os"
	"strings"
	"syscall/js"
)

// In a browser, kapi always runs in demo mode. Its listeners and the simulated servers use the in-memory network of
// the net package, and the page calls the admin listener with kapiFetch.
func init() { //nolint:gochecknoinits // runs before main reads the arguments
	os.Args = []string{"kapi", "--demo"}

	dialer := &net.Dialer{}
	if transport, ok := http.DefaultTransport.(*http.Transport); ok {
		transport.DialContext = dialer.DialContext // net/http uses the fetch of the browser without a dialer
	}

	js.Global().Set("kapiFetch", js.FuncOf(func(_ js.Value, args []js.Value) any {
		method, path, contentType, body := args[0].String(), args[1].String(), args[2].String(), args[3].String()

		start := js.FuncOf(func(_ js.Value, promise []js.Value) any {
			resolve, reject := promise[0], promise[1]
			go func() {
				response, err := callAdmin(method, path, contentType, body)
				if err != nil {
					reject.Invoke(js.Global().Get("Error").New(err.Error()))

					return
				}
				resolve.Invoke(response)
			}()

			return nil
		})
		defer start.Release() // the promise calls it before New returns

		return js.Global().Get("Promise").New(start)
	}))
}

// callAdmin returns the status, the content type and the body of the response.
func callAdmin(method, path, contentType, body string) ([]any, error) {
	req, err := http.NewRequestWithContext(
		context.Background(), method, "http://127.0.0.1:9090"+path, strings.NewReader(body),
	)
	if err != nil {
		return nil, err
	}
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}

	res, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer func() { _ = res.Body.Close() }()

	data, err := io.ReadAll(res.Body)
	if err != nil {
		return nil, err
	}

	return []any{res.StatusCode, res.Header.Get("Content-Type"), string(data)}, nil
}
