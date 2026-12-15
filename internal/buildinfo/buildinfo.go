// Package buildinfo reports injected release metadata and Go VCS build info
// for both the Hostlier CLI and controller executables.
package buildinfo

import (
	"fmt"
	"runtime"
	"runtime/debug"
	"strings"
)

// Version, Commit, and Date are injected at link time via -ldflags in release builds.
var (
	Version string
	Commit  string
	Date    string
)

// Info describes the running Hostlier executable build.
type Info struct {
	Version   string `json:"version"`
	Commit    string `json:"commit,omitempty"`
	Date      string `json:"date,omitempty"`
	GoVersion string `json:"goVersion"`
	OS        string `json:"os"`
	Arch      string `json:"arch"`
}

// Current resolves link-time release metadata with fallback to Go embedded VCS info.
func Current() Info {
	info := Info{
		Version:   strings.TrimSpace(Version),
		Commit:    strings.TrimSpace(Commit),
		Date:      strings.TrimSpace(Date),
		GoVersion: runtime.Version(),
		OS:        runtime.GOOS,
		Arch:      runtime.GOARCH,
	}
	if bi, ok := debug.ReadBuildInfo(); ok && bi != nil {
		if info.Version == "" && bi.Main.Version != "" && bi.Main.Version != "(devel)" {
			info.Version = bi.Main.Version
		}
		var rev, revTime string
		var modified bool
		for _, setting := range bi.Settings {
			switch setting.Key {
			case "vcs.revision":
				rev = setting.Value
			case "vcs.time":
				revTime = setting.Value
			case "vcs.modified":
				modified = setting.Value == "true"
			}
		}
		if info.Commit == "" && rev != "" {
			info.Commit = rev
			if modified {
				info.Commit += "-dirty"
			}
		}
		if info.Date == "" && revTime != "" {
			info.Date = revTime
		}
	}
	if info.Version == "" {
		info.Version = "dev"
	}
	return info
}

// String formats a concise single-line version banner for a named executable.
func (i Info) String(binary string) string {
	details := make([]string, 0, 3)
	if i.Commit != "" {
		short := i.Commit
		if len(short) > 12 && !strings.HasSuffix(short, "-dirty") {
			short = short[:12]
		} else if base, dirty := strings.CutSuffix(short, "-dirty"); dirty && len(base) > 12 {
			short = base[:12] + "-dirty"
		}
		details = append(details, "commit "+short)
	}
	if i.Date != "" {
		details = append(details, "built "+i.Date)
	}
	details = append(details, fmt.Sprintf("%s %s/%s", i.GoVersion, i.OS, i.Arch))
	return fmt.Sprintf("%s %s (%s)", binary, i.Version, strings.Join(details, ", "))
}
