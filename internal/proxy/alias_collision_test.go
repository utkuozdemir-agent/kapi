package proxy_test

import (
	"io"
	"net/http"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/utkuozdemir/kapi/internal/config"
)

func TestAliasCollisionKeepsRealModel(t *testing.T) {
	var got string
	ts, srv, _, _ := relaySetup(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/models" {
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"data":[{"id":"home/coder"},{"id":"target"}]}`)
			return
		}
		b, _ := io.ReadAll(r.Body)
		got = string(b)
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"choices":[]}`)
	}, func(c *config.Config) {
		c.ModelAliases = map[string]config.ModelAliasConfig{"home/coder": {Target: "target"}}
	})
	_, err := srv.RefreshModels(t.Context())
	require.NoError(t, err)
	resp, err := postChat(t.Context(), ts.URL, "sk-alice", `{"model":"home/coder"}`)
	require.NoError(t, err)
	_ = resp.Body.Close()
	require.Equal(t, http.StatusOK, resp.StatusCode)
	require.Contains(t, got, `"model":"home/coder"`, "real advertised model must not be rewritten to alias target")
}

func TestAliasWithUnadvertisedTargetFailsClosed(t *testing.T) {
	ts, srv, _, _ := relaySetup(
		t,
		func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/v1/models" {
				w.Header().Set("Content-Type", "application/json")
				_, _ = io.WriteString(w, `{"data":[{"id":"m"}]}`)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"choices":[]}`)
		},
		func(c *config.Config) {
			c.ModelAliases = map[string]config.ModelAliasConfig{
				"home/coder": {Target: "missing"},
			}
		},
	)
	_, err := srv.RefreshModels(t.Context())
	require.NoError(t, err)
	resp, err := postChat(
		t.Context(),
		ts.URL,
		"sk-alice",
		`{"model":"home/coder","messages":[{"role":"user","content":"hi"}]}`,
	)
	require.NoError(t, err)
	defer func() { _ = resp.Body.Close() }()
	require.Equal(t, http.StatusNotFound, resp.StatusCode)
}
