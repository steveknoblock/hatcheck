package main

import (
	"log"
	"runtime/debug"
)

// logBuildInfo records which code this binary was built from, using the
// version-control details Go embeds at build time (Go 1.18+, when built
// inside a git checkout). It is logged first on startup so a stale or
// unexpected binary is obvious from the log alone, before anything else
// can fail.
func logBuildInfo() {
	info, ok := debug.ReadBuildInfo()
	if !ok {
		log.Println("hatcheck build: no build info embedded")
		return
	}

	rev, modified, built := "unknown", "unknown", "unknown"
	for _, s := range info.Settings {
		switch s.Key {
		case "vcs.revision":
			rev = s.Value
			if len(rev) > 7 {
				rev = rev[:7]
			}
		case "vcs.modified":
			modified = s.Value
		case "vcs.time":
			built = s.Value
		}
	}
	log.Printf("hatcheck build: rev=%s modified=%s commit_time=%s go=%s",
		rev, modified, built, info.GoVersion)
}
