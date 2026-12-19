package proxy

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/utkuozdemir/kapi/internal/config"
)

func FuzzParseDiscoveredModels(f *testing.F) {
	f.Add([]byte(`{"object":"list","data":[{"id":"m1","model_type":"vlm"}]}`), "llm", "")
	f.Add([]byte(`{"data":[{"id":"s1","model_type":"audio_stt"},{"id":"d1","type":"decision"}]}`), "llm", "chat")
	f.Add([]byte(`{"data":[{"id":"i1"}]}`), "images", "image")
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
		}
	})
}
