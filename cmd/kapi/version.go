package main

import (
	"regexp"
	"runtime/debug"
	"strings"
)

// version and commit are set at build time for a release build
// (-ldflags "-X main.version=... -X main.commit=..."). Any other build reads
// what the Go toolchain recorded.
var (
	version string
	commit  string
)

// releaseVersion matches a plain release tag such as v0.2.1.
var releaseVersion = regexp.MustCompile(`^v\d+\.\d+\.\d+$`)

// buildVersion returns the running build label for the page footer, CLI, and logs.
func buildVersion() string {
	info, _ := debug.ReadBuildInfo()

	return describeBuild(version, commit, info)
}

// describeBuild formats a build as "v0.2.1 (abc1234)" for a release,
// "dev (abc1234, modified)" for a dirty checkout, or "dev" when unknown.
func describeBuild(v, c string, info *debug.BuildInfo) string {
	modified := false

	if info != nil {
		if v == "" {
			v = info.Main.Version
		}

		for _, setting := range info.Settings {
			switch setting.Key {
			case "vcs.revision":
				if c == "" {
					c = setting.Value
				}
			case "vcs.modified":
				modified = setting.Value == "true"
			}
		}
	}

	if !releaseVersion.MatchString(v) {
		v = "dev"
	}

	var details []string

	if c != "" {
		details = append(details, c[:min(len(c), 7)])
	}

	if modified {
		details = append(details, "modified")
	}

	if len(details) == 0 {
		return v
	}

	return v + " (" + strings.Join(details, ", ") + ")"
}
