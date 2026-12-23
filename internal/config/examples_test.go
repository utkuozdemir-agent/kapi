package config_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"

	"github.com/utkuozdemir/kapi/internal/config"
)

// TestExamplesLoad keeps the example configs in examples/ loadable as the config schema evolves.
func TestExamplesLoad(t *testing.T) {
	dir := filepath.Join("..", "..", "examples")

	t.Run("minimal", func(t *testing.T) {
		t.Setenv("KAPI_CLIENTS__ALICE_LAPTOP__KEY", "k1")
		t.Setenv("KAPI_CLIENTS__BOB_LAPTOP__KEY", "k2")

		_, err := config.Load([]string{filepath.Join(dir, "minimal.yaml")}, nil)
		require.NoError(t, err)
	})

	t.Run("single host with secrets file", func(t *testing.T) {
		cfg, err := config.Load([]string{
			filepath.Join(dir, "single-host.yaml"),
			filepath.Join(dir, "secrets.yaml"),
		}, nil)
		require.NoError(t, err)
		require.NotEmpty(t, cfg.Clients["bob_default"].Key)
	})

	t.Run("single host with env keys", func(t *testing.T) {
		t.Setenv("KAPI_CLIENTS__ALICE_CLI__KEY", "k1")
		t.Setenv("KAPI_CLIENTS__ALICE_WEBUI__KEY", "k2")
		t.Setenv("KAPI_CLIENTS__BOB_DEFAULT__KEY", "k3")

		_, err := config.Load([]string{filepath.Join(dir, "single-host.yaml")}, nil)
		require.NoError(t, err)
	})

	t.Run("trusted header", func(t *testing.T) {
		_, err := config.Load([]string{filepath.Join(dir, "trusted-header.yaml")}, nil)
		require.NoError(t, err)
	})

	t.Run("multi upstream", func(t *testing.T) {
		t.Setenv("KAPI_UPSTREAM__API_KEY", "k-llm")
		t.Setenv("KAPI_UPSTREAMS__IMAGE_FAST__API_KEY", "k-img")

		cfg, err := config.Load([]string{filepath.Join(dir, "multi-upstream.yaml")}, nil)
		require.NoError(t, err)
		require.Len(t, cfg.ResolvedUpstreams(), 2)
	})

	t.Run("multi host", func(t *testing.T) {
		cfg, err := config.Load([]string{filepath.Join(dir, "multi-host.yaml")}, nil)
		require.NoError(t, err)
		require.Len(t, cfg.ResolvedGroups(), 2)
	})

	t.Run("helm values", func(t *testing.T) {
		raw, err := os.ReadFile(filepath.Join(dir, "helm-values.yaml"))
		require.NoError(t, err)

		var values struct {
			Config map[string]any `yaml:"config"`
		}
		require.NoError(t, yaml.Unmarshal(raw, &values))

		cfgYAML, err := yaml.Marshal(values.Config)
		require.NoError(t, err)

		path := filepath.Join(t.TempDir(), "config.yaml")
		require.NoError(t, os.WriteFile(path, cfgYAML, 0o600))

		t.Setenv("KAPI_CLIENTS__ALICE_CLI__KEY", "k1")
		t.Setenv("KAPI_CLIENTS__BOB_DEFAULT__KEY", "k2")

		_, err = config.Load([]string{path}, nil)
		require.NoError(t, err)
	})
}
