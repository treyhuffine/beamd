package edge

import (
	"context"
	"log/slog"
	"time"

	"github.com/dynamismlabs/beamd/internal/release"
)

// releaseCheck is how often an edge with a releases_url looks for a new version.
const releaseCheck = 30 * time.Minute

// watchReleases keeps the newest published version at hand until shutdown.
func (e *Edge) watchReleases() {
	tick := time.NewTicker(releaseCheck)
	defer tick.Stop()
	for {
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		v, err := release.Latest(ctx, e.cfg.ReleasesURL)
		cancel()
		if err != nil {
			slog.Warn("edge: could not look up the newest version", "err", err.Error())
		} else if e.newest.Swap(&v) == nil {
			slog.Info("edge: telling clients about the newest version", "version", v)
		}
		select {
		case <-e.shutdown:
			return
		case <-tick.C:
		}
	}
}

// latestVersion is the version clients should be on, or "" if this edge can't
// say. Without a releases_url that's the edge's own.
func (e *Edge) latestVersion() string {
	if e.cfg.ReleasesURL != "" {
		if v := e.newest.Load(); v != nil {
			return *v
		}
		return ""
	}
	if release.Valid(e.version) {
		return e.version
	}
	return ""
}
