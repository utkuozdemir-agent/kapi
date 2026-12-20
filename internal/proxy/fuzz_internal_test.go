package proxy

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/utkuozdemir/kapi/internal/config"
	"github.com/utkuozdemir/kapi/internal/policy"
)

func FuzzParseDiscoveredModels(f *testing.F) {
	f.Add([]byte(`{"object":"list","data":[{"id":"m1","model_type":"vlm","max_model_len":131072}]}`), "llm", "")
	f.Add([]byte(`{"data":[{"id":"m2","context_window":65536,"max_model_len":131072}]}`), "llm", "")
	f.Add([]byte(`{"data":[{"id":"m3","context_window":-1,"max_model_len":-5}]}`), "llm", "")
	f.Add([]byte(`{"data":[{"id":"s1","model_type":"audio_stt"},{"id":"d1","type":"decision"}]}`), "llm", "chat")
	f.Add([]byte(`{"data":[{"id":"i1"}]}`), "images", "image")
	f.Add([]byte(`{"data":[{"id":"r1","status":{"value":"loaded"}},{"id":"r2","status":"ready"}]}`), "llama", "")
	f.Add([]byte(`{invalid`), "llm", "")
	f.Add([]byte(`null`), "llm", "")

	validKinds := map[string]bool{
		"":                                true,
		string(config.ModelKindChat):      true,
		string(config.ModelKindEmbedding): true,
		string(config.ModelKindImage):     true,
		string(config.ModelKindAudio):     true,
		string(config.ModelKindRerank):    true,
		string(config.ModelKindDecision):  true,
	}

	f.Fuzz(func(t *testing.T, data []byte, upstreamName, defaultKind string) {
		_ = parseRawModelItems(data)
		models, err := parseDiscoveredModels(data, upstreamName, defaultKind)
		if err != nil {
			return
		}

		for _, m := range models {
			require.NotEmpty(t, m.ID)
			require.True(t, validKinds[m.Kind], "unexpected kind %q", m.Kind)
			require.GreaterOrEqual(t, m.ContextWindow, 0)
			switch m.LoadState {
			case "", policy.ModelStateLoaded, policy.ModelStateLoading, policy.ModelStateUnloaded:
			default:
				t.Fatalf("unexpected load state %q", m.LoadState)
			}
		}
	})
}

func TestParseDiscoveredModelsContextWindow(t *testing.T) {
	t.Parallel()

	raw := []byte(`{"data":[
		{"id":"prefers-ctx","model_type":"vlm","context_window":65536,"max_model_len":131072},
		{"id":"falls-back","model_type":"vlm","max_model_len":262144},
		{"id":"negative","model_type":"llm","context_window":-10,"max_model_len":-20},
		{"id":"absent","model_type":"embedding"}
	]}`)

	got, err := parseDiscoveredModels(raw, "default", "")
	require.NoError(t, err)
	require.Len(t, got, 4)
	require.Equal(t, 65536, got[0].ContextWindow)
	require.Equal(t, 262144, got[1].ContextWindow)
	require.Equal(t, 0, got[2].ContextWindow)
	require.Equal(t, 0, got[3].ContextWindow)
}
