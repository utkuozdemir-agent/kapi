package proxy

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/utkuozdemir/kapi/internal/config"
	"github.com/utkuozdemir/kapi/internal/fakebackend"
	"github.com/utkuozdemir/kapi/internal/policy"
)

func TestParseOMLXStatusAliasAndUnknown(t *testing.T) {
	raw := []byte(`{
		"final_ceiling": 111669149696,
		"current_model_memory": 83117477720,
		"model_count": 3,
		"loaded_count": 1,
		"models": [
			{"id": "org/model-a-raw", "model_alias": "model-a", "loaded": true, "is_loading": false, "actual_size": 42000000000},
			{"id": "model-b", "loaded": false, "is_loading": true, "actual_size": 0},
			{"id": "model-c", "loaded": false, "is_loading": false, "actual_size": 0}
		]
	}`)

	rt, err := parseOMLXStatus(raw)
	require.NoError(t, err)
	require.NotNil(t, rt.MemoryUsedBytes)
	require.Equal(t, int64(83117477720), *rt.MemoryUsedBytes)
	require.NotNil(t, rt.MemoryLimitBytes)
	require.Equal(t, int64(111669149696), *rt.MemoryLimitBytes)
	require.False(t, rt.DefaultUnloaded)

	require.Equal(t, policy.ModelStateLoaded, rt.Models["model-a"].State)
	require.NotNil(t, rt.Models["model-a"].MemoryBytes)
	require.Equal(t, int64(42000000000), *rt.Models["model-a"].MemoryBytes)
	require.Equal(t, policy.ModelStateLoading, rt.Models["model-b"].State)
	require.Nil(t, rt.Models["model-b"].MemoryBytes)
	require.Equal(t, policy.ModelStateUnloaded, rt.Models["model-c"].State)
	_, hasRaw := rt.Models["org/model-a-raw"]
	require.False(t, hasRaw)
	t.Run("missing loaded and is_loading stays unknown", func(t *testing.T) {
		raw := []byte(`{"models":[{"id":"mystery"}]}`)
		rt, err := parseOMLXStatus(raw)
		require.NoError(t, err)
		require.Empty(t, rt.Models)
	})
}

func TestParseOllamaPSSizeVRAMStrict(t *testing.T) {
	t.Run("preserves explicit zero vram", func(t *testing.T) {
		raw := []byte(`{
			"models": [
				{"name": "cpu-model:latest", "model": "cpu-model:latest", "size": 20000000000, "size_vram": 0},
				{"name": "gpu-model:7b", "model": "gpu-model:7b", "size": 6000000000, "size_vram": 5000000000}
			]
		}`)

		rt, err := parseOllamaPS(raw)
		require.NoError(t, err)
		require.True(t, rt.DefaultUnloaded)
		require.NotNil(t, rt.MemoryUsedBytes)
		require.Equal(t, int64(5000000000), *rt.MemoryUsedBytes)
		require.NotNil(t, rt.Models["cpu-model:latest"].MemoryBytes)
		require.Zero(t, *rt.Models["cpu-model:latest"].MemoryBytes)
		require.Equal(t, int64(5000000000), *rt.Models["gpu-model:7b"].MemoryBytes)
	})

	t.Run("empty list reports zero memory and default unloaded", func(t *testing.T) {
		rt, err := parseOllamaPS([]byte(`{"models":[]}`))
		require.NoError(t, err)
		require.True(t, rt.DefaultUnloaded)
		require.NotNil(t, rt.MemoryUsedBytes)
		require.Zero(t, *rt.MemoryUsedBytes)
		require.Empty(t, rt.Models)
	})

	t.Run("missing models array returns error", func(t *testing.T) {
		_, err := parseOllamaPS([]byte(`{"error":"backend unavailable"}`))
		require.Error(t, err)
	})

	t.Run("mixed size_vram omits aggregate sum and normalizes latest", func(t *testing.T) {
		raw := []byte(`{"models":[
			{"name":"llama3:latest","size_vram":8000000000},
			{"name":"qwen:7b"}
		]}`)
		rt, err := parseOllamaPS(raw)
		require.NoError(t, err)
		require.Nil(t, rt.MemoryUsedBytes)
		require.Equal(t, policy.ModelStateLoaded, rt.Models["llama3:latest"].State)
		require.Equal(t, policy.ModelStateLoaded, rt.Models["llama3"].State)
		require.NotNil(t, rt.Models["llama3"].MemoryBytes)
		require.Equal(t, int64(8000000000), *rt.Models["llama3"].MemoryBytes)
	})
}

func TestParseLMStudioModels(t *testing.T) {
	raw := []byte(`{
		"object": "list",
		"data": [
			{"id": "qwen-7b", "state": "loaded"},
			{"id": "llama-8b", "state": "not-loaded"}
		]
	}`)

	rt, err := parseLMStudioModels(raw)
	require.NoError(t, err)
	require.Equal(t, policy.ModelStateLoaded, rt.Models["qwen-7b"].State)
	require.Equal(t, policy.ModelStateUnloaded, rt.Models["llama-8b"].State)
	require.Nil(t, rt.MemoryUsedBytes)
	require.Nil(t, rt.MemoryLimitBytes)
}

func TestParseDiscoveredModelsLlamaCPPRouterStatus(t *testing.T) {
	raw := []byte(`{
		"object": "list",
		"data": [
			{"id": "m-loaded", "status": {"value": "loaded"}},
			{"id": "m-loading", "status": {"value": "loading"}},
			{"id": "m-cold", "status": {"value": "unloaded"}},
			{"id": "m-generic-str", "status": "ready"},
			{"id": "m-bad-value", "status": {"value": 123}}
		]
	}`)

	models, err := parseDiscoveredModels(raw, "default", "")
	require.NoError(t, err)
	require.Len(t, models, 5)
	require.Equal(t, policy.ModelStateLoaded, models[0].LoadState)
	require.Equal(t, policy.ModelStateLoading, models[1].LoadState)
	require.Equal(t, policy.ModelStateUnloaded, models[2].LoadState)
	require.Empty(t, models[3].LoadState)
	require.Empty(t, models[4].LoadState)
}

func TestRuntimePollingAndDuplicateRoutingJoin(t *testing.T) {
	omlx := fakebackend.New(fakebackend.Config{
		Type:             "omlx",
		APIKey:           "secret-omlx",
		MemoryUsedBytes:  40 << 30,
		MemoryLimitBytes: 100 << 30,
		Models: []fakebackend.Model{
			{ID: "raw-shared", Alias: "shared", LoadState: "unloaded"},
			{ID: "omlx-only", LoadState: "loaded", MemoryBytes: 20 << 30},
		},
	})
	defer omlx.Close()

	ollama := fakebackend.New(fakebackend.Config{
		Type: "ollama",
		Models: []fakebackend.Model{
			{ID: "shared", LoadState: "loaded", MemoryBytes: 12 << 30},
			{ID: "ollama-cold", LoadState: "unloaded"},
		},
	})
	defer ollama.Close()

	lms := fakebackend.New(fakebackend.Config{
		Type: "lmstudio",
		Models: []fakebackend.Model{
			{ID: "lms-warm", LoadState: "loaded"},
		},
	})
	defer lms.Close()

	llama := fakebackend.New(fakebackend.Config{
		Type: "llamacpp",
		Models: []fakebackend.Model{
			{ID: "llama-router", LoadState: "loading"},
		},
	})
	defer llama.Close()

	cfg := config.Default()
	cfg.Upstream = config.UpstreamConfig{
		Type:   "omlx",
		URL:    omlx.URL,
		APIKey: "secret-omlx",
	}
	cfg.Upstreams = map[string]config.NamedUpstreamConfig{
		"ollama_box": {Type: "ollama", URL: ollama.URL},
		"lms_box":    {Type: "lmstudio", URL: lms.URL},
		"llama_box":  {Type: "llamacpp", URL: llama.URL},
	}
	cfg.Users = map[string]config.UserConfig{"admin": {Name: "Admin", Role: config.RoleAdmin}}
	cfg.Clients = map[string]config.ClientConfig{"c": {User: "admin", Key: "k"}}

	eng, err := policy.New(cfg, "", time.Now)
	require.NoError(t, err)
	srv, err := New(cfg, eng, nil, nil, nil)
	require.NoError(t, err)

	ctx := context.Background()
	_, err = srv.RefreshModels(ctx)
	require.NoError(t, err)
	for _, target := range srv.upstreams {
		if runtimeEndpointPath(target.upType) != "" {
			srv.pollRuntimeOnce(ctx, target, "")
		}
	}

	snap := eng.Snapshot()
	require.True(t, snap.Upstream.Healthy)
	// Duplicate "shared" routes to primary ("default", omlx), so it must report omlx's unloaded state.
	require.Equal(t, "default", snap.ModelUpstreams["shared"])
	require.Equal(t, policy.ModelStateUnloaded, snap.ModelRuntime["shared"].State)
	require.Equal(t, policy.ModelStateLoaded, snap.ModelRuntime["omlx-only"].State)
	require.Equal(t, policy.ModelStateUnloaded, snap.ModelRuntime["ollama-cold"].State)
	require.Equal(t, policy.ModelStateLoaded, snap.ModelRuntime["lms-warm"].State)
	require.Equal(t, policy.ModelStateLoading, snap.ModelRuntime["llama-router"].State)

	// Poll failure clears stale runtime values immediately without marking upstream unhealthy.
	omlx.SetStatusError(503)
	for _, target := range srv.upstreams {
		if runtimeEndpointPath(target.upType) != "" {
			srv.pollRuntimeOnce(ctx, target, "")
		}
	}
	snap = eng.Snapshot()
	require.True(t, snap.Upstream.Healthy)
	require.NotEmpty(t, snap.UpstreamRuntime["default"].Error)
	require.Nil(t, snap.UpstreamRuntime["default"].MemoryUsedBytes)
	_, stillPresent := snap.ModelRuntime["omlx-only"]
	require.False(t, stillPresent)
}

func FuzzParseOMLXStatus(f *testing.F) {
	f.Add(
		[]byte(
			`{"final_ceiling":100,"current_model_memory":40,"models":[{"id":"m1","model_alias":"a1","loaded":true,"is_loading":false,"actual_size":40}]}`,
		),
	)
	f.Add([]byte(`{}`))
	f.Fuzz(func(_ *testing.T, data []byte) {
		_, _ = parseOMLXStatus(data)
	})
}

func FuzzParseOllamaPS(f *testing.F) {
	f.Add([]byte(`{"models":[{"name":"m1:latest","size":10,"size_vram":0}]}`))
	f.Add([]byte(`{"models":[]}`))
	f.Fuzz(func(_ *testing.T, data []byte) {
		_, _ = parseOllamaPS(data)
	})
}

func FuzzParseLMStudioModels(f *testing.F) {
	f.Add([]byte(`{"data":[{"id":"m1","state":"loaded"},{"id":"m2","state":"not-loaded"}]}`))
	f.Add([]byte(`{}`))
	f.Fuzz(func(_ *testing.T, data []byte) {
		_, _ = parseLMStudioModels(data)
	})
}
