package daemon

import (
	"context"
	"net/http"
	"strconv"
	"sync"

	"github.com/dynamismlabs/beamd/internal/client"
)

// keptVisits is how many visits a process remembers for `beamd logs`.
const keptVisits = 200

// Visit is a visit and its place in the order they came in, counted from 1.
type Visit struct {
	Seq int `json:"seq"`
	client.Visit
}

// Visits remembers the last visits to this process's links. They stay in memory
// and are gone when the process ends.
type Visits struct {
	mu   sync.Mutex
	last []Visit
	seq  int
}

// Add is meant for client.Options.OnVisit.
func (v *Visits) Add(visit client.Visit) {
	v.mu.Lock()
	defer v.mu.Unlock()
	v.seq++
	if len(v.last) == keptVisits {
		v.last = append(v.last[:0], v.last[1:]...)
	}
	v.last = append(v.last, Visit{Seq: v.seq, Visit: visit})
}

// Since returns the remembered visits that came in after the one numbered after.
func (v *Visits) Since(after int) []Visit {
	v.mu.Lock()
	defer v.mu.Unlock()
	if after > v.seq {
		after = 0 // counted by a process that has since been replaced
	}
	for i, visit := range v.last {
		if visit.Seq > after {
			return append([]Visit{}, v.last[i:]...)
		}
	}
	return []Visit{}
}

func (v *Visits) serve(w http.ResponseWriter, r *http.Request) {
	after, _ := strconv.Atoi(r.URL.Query().Get("after"))
	writeJSON(w, http.StatusOK, v.Since(after))
}

// OpenSockets returns the sockets of the processes that hold this account's
// links: the agent, if it runs, and foreground commands.
func OpenSockets(ctx context.Context, agentSocket string) []string {
	if agentSocket == "" {
		return nil
	}
	var sockets []string
	if IsRunning(agentSocket) {
		sockets = append(sockets, agentSocket)
	}
	for _, held := range listHeld(ctx, agentSocket) {
		sockets = append(sockets, held.socket)
	}
	return sockets
}
