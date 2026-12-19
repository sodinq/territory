// Package version holds the build identity, overridden at link time:
//
//	go build -ldflags "-X .../internal/version.Version=v0.3.0 ..."
package version

import (
	"fmt"
	"runtime"
)

var (
	Version   = "v1.1.0-dev"
	GitCommit = "unknown"
	BuildDate = "unknown"
)

type Info struct {
	Version   string `json:"version"`
	GitCommit string `json:"gitCommit"`
	BuildDate string `json:"buildDate"`
	GoVersion string `json:"goVersion"`
	Platform  string `json:"platform"`
}

func Get() Info {
	return Info{
		Version:   Version,
		GitCommit: GitCommit,
		BuildDate: BuildDate,
		GoVersion: runtime.Version(),
		Platform:  runtime.GOOS + "/" + runtime.GOARCH,
	}
}

func String() string {
	return fmt.Sprintf("%s (%s, %s, %s)", Version, GitCommit, BuildDate, runtime.Version())
}
