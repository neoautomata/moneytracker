package version

import (
	"runtime/debug"
	"testing"
	"time"
)

func TestFormat(t *testing.T) {
	t.Parallel()

	zurich := time.FixedZone("CET", 3600)
	baseUTC := time.Date(2026, 12, 20, 13, 26, 45, 0, time.UTC)
	baseCET := time.Date(2026, 12, 20, 14, 26, 45, 0, zurich)

	tests := []struct {
		name       string
		ts         time.Time
		commitHash string
		want       string
	}{
		{
			name:       "utc with full commit hash",
			ts:         baseUTC,
			commitHash: "a1b2c3d4e5f60718293a4b5c6d7e8f9012345678",
			want:       "2026.12.20_1326-a1b2c3d",
		},
		{
			name:       "non-utc timezone converts to utc",
			ts:         baseCET,
			commitHash: "A1B2C3D4E5",
			want:       "2026.12.20_1326-a1b2c3d",
		},
		{
			name:       "short commit hash preserved",
			ts:         baseUTC,
			commitHash: "1234",
			want:       "2026.12.20_1326-1234",
		},
		{
			name:       "empty commit hash omits suffix",
			ts:         baseUTC,
			commitHash: "",
			want:       "2026.12.20_1326",
		},
		{
			name:       "whitespace commit hash omits suffix",
			ts:         baseUTC,
			commitHash: "   \t\n ",
			want:       "2026.12.20_1326",
		},
		{
			name:       "invalid non-hex commit hash omits suffix",
			ts:         baseUTC,
			commitHash: "not-a-hash!",
			want:       "2026.12.20_1326",
		},
		{
			name:       "commit hash with surrounding spaces trimmed",
			ts:         baseUTC,
			commitHash: "  deadbeef00  ",
			want:       "2026.12.20_1326-deadbee",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := format(tc.ts, tc.commitHash); got != tc.want {
				t.Fatalf("format(%v, %q) = %q, want %q", tc.ts, tc.commitHash, got, tc.want)
			}
		})
	}
}

func TestResolve(t *testing.T) {
	t.Parallel()

	staticBuildInfo := func(settings ...debug.BuildSetting) func() (*debug.BuildInfo, bool) {
		return func() (*debug.BuildInfo, bool) {
			return &debug.BuildInfo{Settings: settings}, true
		}
	}

	tests := []struct {
		name          string
		injected      string
		readBuildInfo func() (*debug.BuildInfo, bool)
		want          string
	}{
		{
			name:     "injected version takes precedence",
			injected: "2026.12.20_1326-abc1234",
			readBuildInfo: staticBuildInfo(
				debug.BuildSetting{Key: "vcs.time", Value: "2025-01-01T00:00:00Z"},
				debug.BuildSetting{Key: "vcs.revision", Value: "999999999999"},
			),
			want: "2026.12.20_1326-abc1234",
		},
		{
			name:     "injected version trims spaces",
			injected: "  2026.12.20_1326  ",
			want:     "2026.12.20_1326",
		},
		{
			name:     "whitespace injected falls back to build info",
			injected: "   ",
			readBuildInfo: staticBuildInfo(
				debug.BuildSetting{Key: "vcs.time", Value: "2026-12-20T13:26:59Z"},
				debug.BuildSetting{Key: "vcs.revision", Value: "ABCDEF0123456789"},
			),
			want: "2026.12.20_1326-abcdef0",
		},
		{
			name: "build info with fractional seconds and no revision",
			readBuildInfo: staticBuildInfo(
				debug.BuildSetting{Key: "vcs.time", Value: "2026-03-04T05:06:07.123456Z"},
			),
			want: "2026.03.04_0506",
		},
		{
			name: "build info with offset converts to utc",
			readBuildInfo: staticBuildInfo(
				debug.BuildSetting{Key: "vcs.time", Value: "2026-12-20T15:26:00+02:00"},
				debug.BuildSetting{Key: "vcs.revision", Value: "0123456789"},
			),
			want: "2026.12.20_1326-0123456",
		},
		{
			name: "build info with invalid time returns empty",
			readBuildInfo: staticBuildInfo(
				debug.BuildSetting{Key: "vcs.time", Value: "not-a-timestamp"},
				debug.BuildSetting{Key: "vcs.revision", Value: "0123456789"},
			),
			want: "",
		},
		{
			name: "build info with revision but no time returns empty",
			readBuildInfo: staticBuildInfo(
				debug.BuildSetting{Key: "vcs.revision", Value: "0123456789"},
			),
			want: "",
		},
		{
			name:          "nil reader returns empty",
			readBuildInfo: nil,
			want:          "",
		},
		{
			name: "unavailable build info returns empty",
			readBuildInfo: func() (*debug.BuildInfo, bool) {
				return nil, false
			},
			want: "",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := resolve(tc.injected, tc.readBuildInfo); got != tc.want {
				t.Fatalf("resolve(%q) = %q, want %q", tc.injected, got, tc.want)
			}
		})
	}
}

func TestCurrent(t *testing.T) {
	t.Parallel()
	// Current must succeed without panicking regardless of build flags.
	_ = Current()
}
