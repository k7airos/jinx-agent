package version

import "strings"

// Version metadata defaults to the repository baseline release and can be
// overridden at build time via -ldflags.
var (
	Version   = "0.1.0" // x-release-please-version
	Commit    = "unknown"
	BuildTime = "unknown"
)

// Info describes the running build version metadata.
type Info struct {
	Version   string `json:"version"`
	Commit    string `json:"commit"`
	BuildTime string `json:"build_time"`
}

// Current returns the normalized build metadata for this binary.
func Current() Info {
	return Info{
		Version:   Display(),
		Commit:    Commit,
		BuildTime: BuildTime,
	}
}

// Display formats Version with a leading "v" prefix.
func Display() string {
	v := strings.TrimSpace(Version)
	if v == "" {
		return "v0.0.0-dev"
	}
	return "v" + strings.TrimPrefix(v, "v")
}
