package daemon

import (
	"testing"

	"github.com/dynamismlabs/beamd/internal/client"
)

func TestVisitsKeepsTheLastOnes(t *testing.T) {
	v := &Visits{}
	if got := v.Since(0); got == nil || len(got) != 0 {
		t.Errorf("before any visit = %#v, want an empty list", got)
	}
	for range keptVisits + 5 {
		v.Add(client.Visit{Path: "/"})
	}
	got := v.Since(0)
	if len(got) != keptVisits || got[0].Seq != 6 || got[len(got)-1].Seq != keptVisits+5 {
		t.Errorf("kept %d, from %d to %d", len(got), got[0].Seq, got[len(got)-1].Seq)
	}
	if got := v.Since(keptVisits + 4); len(got) != 1 {
		t.Errorf("after the one before last = %d visits, want 1", len(got))
	}
	// A caller that counted along with the process before this one.
	if got := v.Since(10_000); len(got) != keptVisits {
		t.Errorf("after a restart = %d visits, want all", len(got))
	}
}
