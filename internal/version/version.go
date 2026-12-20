// Package version resolves and formats the build version of moneytracker.
package version

import (
	"runtime/debug"
	"strings"
	"time"
)

const (
	timestampLayout = "2006.01.02_1504"
	shortHashLength = 7
)

// buildVersion receives a build-time version string from -ldflags.
var buildVersion string

// Current returns the embedded build version, or an empty string when unavailable.
func Current() string {
	return resolve(buildVersion, debug.ReadBuildInfo)
}

func resolve(injected string, readBuildInfo func() (*debug.BuildInfo, bool)) string {
	if trimmed := strings.TrimSpace(injected); trimmed != "" {
		return trimmed
	}
	if readBuildInfo == nil {
		return ""
	}
	info, ok := readBuildInfo()
	if !ok || info == nil {
		return ""
	}

	var vcsTime string
	var vcsRevision string
	for _, setting := range info.Settings {
		switch setting.Key {
		case "vcs.time":
			vcsTime = strings.TrimSpace(setting.Value)
		case "vcs.revision":
			vcsRevision = strings.TrimSpace(setting.Value)
		}
	}
	if vcsTime == "" {
		return ""
	}

	parsedTime, err := time.Parse(time.RFC3339Nano, vcsTime)
	if err != nil {
		return ""
	}
	return format(parsedTime, vcsRevision)
}

func format(ts time.Time, commitHash string) string {
	base := ts.UTC().Format(timestampLayout)
	shortHash := normalizeCommitHash(commitHash)
	if shortHash == "" {
		return base
	}
	return base + "-" + shortHash
}

func normalizeCommitHash(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ""
	}
	for i := 0; i < len(trimmed); i++ {
		if !isHexDigit(trimmed[i]) {
			return ""
		}
	}
	if len(trimmed) > shortHashLength {
		trimmed = trimmed[:shortHashLength]
	}
	return strings.ToLower(trimmed)
}

func isHexDigit(b byte) bool {
	return (b >= '0' && b <= '9') || (b >= 'a' && b <= 'f') || (b >= 'A' && b <= 'F')
}
