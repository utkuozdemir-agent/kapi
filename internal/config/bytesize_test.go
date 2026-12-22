package config_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/utkuozdemir/kapi/internal/config"
)

func TestParseByteSize(t *testing.T) {
	for raw, want := range map[string]config.ByteSize{
		"1024":     1024,
		"104GB":    104_000_000_000,
		"104 GiB":  104 << 30, // 104 GiB
		"1.5kb":    1500,
		" 57.5gib": 115 << 29, // 57.5 GiB
	} {
		got, err := config.ParseByteSize(raw)
		require.NoError(t, err, raw)
		require.Equal(t, want, got, raw)
	}
	for _, raw := range []string{"", "0", "GB", "-1GB", "5 bananas", "1e400GB", "NaN", "Inf", "99999999999TB"} {
		_, err := config.ParseByteSize(raw)
		require.Error(t, err, raw)
	}
}

func FuzzParseByteSize(f *testing.F) {
	for _, s := range []string{"104GB", "57.1GiB", "0", "-1", "1e400", "NaN", "8 TiB"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, raw string) {
		if got, err := config.ParseByteSize(raw); err == nil {
			require.GreaterOrEqual(t, got, config.ByteSize(0), raw)
		}
	})
}
