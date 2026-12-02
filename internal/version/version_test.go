package version

import "testing"

func TestDisplayAndCurrent(t *testing.T) {
	origVersion, origCommit, origBuildTime := Version, Commit, BuildTime
	t.Cleanup(func() {
		Version, Commit, BuildTime = origVersion, origCommit, origBuildTime
	})

	if got := Display(); got == "" || got[0] != 'v' {
		t.Fatalf("expected leading v in default Display(), got %q", got)
	}

	Version = "v1.2.3"
	Commit = "abc1234"
	BuildTime = "2026-12-02T00:00:00Z"
	info := Current()
	if info.Version != "v1.2.3" || info.Commit != "abc1234" || info.BuildTime != "2026-12-02T00:00:00Z" {
		t.Fatalf("unexpected Info: %+v", info)
	}

	Version = "  "
	if got := Display(); got != "v0.0.0-dev" {
		t.Fatalf("expected fallback v0.0.0-dev, got %q", got)
	}
}
