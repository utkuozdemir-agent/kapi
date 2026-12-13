package main

import (
	"runtime/debug"
	"testing"
)

func TestDescribeBuild(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name    string
		version string
		commit  string
		info    *debug.BuildInfo
		want    string
	}{
		{
			name:    "release with full commit",
			version: "v0.2.1",
			commit:  "abcdef1234567890",
			want:    "v0.2.1 (abcdef1)",
		},
		{
			name: "pseudo version from build info",
			info: &debug.BuildInfo{
				Main: debug.Module{Version: "v0.2.1-0.20261213220000-abcdef123456"},
				Settings: []debug.BuildSetting{
					{Key: "vcs.revision", Value: "abcdef1234567890"},
				},
			},
			want: "dev (abcdef1)",
		},
		{
			name: "dirty checkout",
			info: &debug.BuildInfo{
				Settings: []debug.BuildSetting{
					{Key: "vcs.revision", Value: "abcdef1234567890"},
					{Key: "vcs.modified", Value: "true"},
				},
			},
			want: "dev (abcdef1, modified)",
		},
		{
			name: "empty",
			want: "dev",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			if got := describeBuild(tc.version, tc.commit, tc.info); got != tc.want {
				t.Fatalf("describeBuild = %q, want %q", got, tc.want)
			}
		})
	}
}
