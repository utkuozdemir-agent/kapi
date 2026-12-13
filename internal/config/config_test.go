package config_test

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/spf13/pflag"
	"github.com/stretchr/testify/require"

	"github.com/utkuozdemir/kapi/internal/config"
)

func TestLoadLayeredConfigAndEnv(t *testing.T) {
	dir := t.TempDir()
	basePath := filepath.Join(dir, "config.yaml")
	secretPath := filepath.Join(dir, "secrets.yaml")

	baseYAML := `
upstream:
  url: http://127.0.0.1:8000
policy:
  default_member_access: deny
  auto_reserve_cooldown: 15m
users:
  alice:
    name: Alice
    role: admin
  bob:
    name: Bob
    role: member
clients:
  alice_cli:
    user: alice
    auto_reserve: true
  bob_default:
    user: bob
`
	overlayYAML := `
clients:
  bob_default:
    key: sk-bob-test
`

	require.NoError(t, os.WriteFile(basePath, []byte(baseYAML), 0o600))
	require.NoError(t, os.WriteFile(secretPath, []byte(overlayYAML), 0o600))

	t.Setenv("KAPI_CLIENTS__ALICE_CLI__KEY", "sk-alice-env")
	t.Setenv("KAPI_UPSTREAM__RETRY_ON_STATUS", "507,503")
	t.Setenv("KAPI_SERVICE_HOST", "10.96.0.1")
	t.Setenv("KAPI_PORT_8080_TCP_ADDR", "10.96.0.1")
	t.Setenv("KAPI_ADMIN_SERVICE_PORT", "9090")

	flags := pflag.NewFlagSet("test", pflag.ContinueOnError)
	flags.StringArray("config", nil, "")
	flags.String("proxy-listen", ":8080", "")
	flags.String("admin-listen", ":9090", "")
	flags.String("state-file", "state.yaml", "")
	require.NoError(t, flags.Parse([]string{"--config", basePath, "--admin-listen", ":9999"}))

	cfg, err := config.Load([]string{basePath, secretPath}, flags)
	require.NoError(t, err)

	require.Equal(t, ":8080", cfg.ProxyListen)
	require.Equal(t, ":9999", cfg.AdminListen)
	require.Equal(t, 15*time.Minute, cfg.Policy.AutoReserveCooldown)
	require.Equal(t, []int{507, 503}, cfg.Upstream.RetryOnStatus)
	require.Empty(t, cfg.Upstream.APIKey)

	require.Equal(t, "sk-alice-env", cfg.Clients["alice_cli"].Key)
	require.Equal(t, "alice", cfg.Clients["alice_cli"].User)
	require.True(t, cfg.Clients["alice_cli"].AutoReserve)
	require.Equal(t, "sk-bob-test", cfg.Clients["bob_default"].Key)
	require.Equal(t, []string{"alice", "bob"}, cfg.SortedUserIDs())
}

func TestValidateRejectsInvalidConfigs(t *testing.T) {
	tests := []struct {
		name string
		yaml string
	}{
		{
			name: "uppercase user id",
			yaml: `
upstream:
  url: http://127.0.0.1:8000
users:
  Alice:
    name: Alice
    role: admin
clients:
  alice_cli:
    user: Alice
    key: k1
`,
		},
		{
			name: "duplicate client keys",
			yaml: `
upstream:
  url: http://127.0.0.1:8000
users:
  alice:
    name: Alice
    role: admin
clients:
  c1:
    user: alice
    key: same
  c2:
    user: alice
    key: same
`,
		},
		{
			name: "unknown yaml field",
			yaml: `
upstream:
  url: http://127.0.0.1:8000
  typo_field: true
users:
  alice:
    name: Alice
    role: admin
clients:
  c1:
    user: alice
    key: k1
`,
		},
		{
			name: "same proxy and admin listen",
			yaml: `
proxy_listen: ":8080"
admin_listen: ":8080"
upstream:
  url: http://127.0.0.1:8000
users:
  alice:
    name: Alice
    role: admin
clients:
  c1:
    user: alice
    key: k1
`,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			_, err := config.LoadBytes([]byte(tc.yaml))
			require.Error(t, err)
		})
	}
}

func FuzzLoadBytes(f *testing.F) {
	f.Add(
		[]byte(
			"upstream:\n  url: http://127.0.0.1:8000\nusers:\n  a:\n    name: A\n    role: admin\nclients:\n  c:\n    user: a\n    key: k\n",
		),
	)
	f.Add([]byte("not: [valid: yaml"))
	f.Add([]byte(""))

	f.Fuzz(func(_ *testing.T, data []byte) {
		_, _ = config.LoadBytes(data)
	})
}
