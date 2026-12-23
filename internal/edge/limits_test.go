package edge

import (
	"testing"

	"github.com/dynamismlabs/beamd/internal/auth"
	"github.com/dynamismlabs/beamd/internal/config"
)

func TestTunnelLimitDefaults(t *testing.T) {
	for _, tt := range []struct {
		name, store               string
		configured, granted, want int
	}{
		{"self hosted unlimited", "file:tokens.json", 0, 0, 0},
		{"self hosted negative unlimited", "file:tokens.json", -1, 0, 0},
		{"hosted negative fallback", "https://control.test/verify-token", -1, 0, 25},
		{"existing explicit cap", "file:tokens.json", 25, 0, 25},
		{"hosted missing grant", "https://control.test/verify-token", 0, 0, 25},
		{"hosted HTTP without discovery", "http://control.test/verify-token", 0, 0, 25},
		{"hosted configured fallback", "https://control.test/verify-token", 12, 0, 12},
		{"hosted free grant", "https://control.test/verify-token", 0, 25, 25},
		{"hosted paid grant", "https://control.test/verify-token", 0, 1000, 1000},
	} {
		t.Run(tt.name, func(t *testing.T) {
			e := &Edge{cfg: &config.Server{TokenStore: tt.store, MaxTunnelsPerToken: tt.configured}}
			sess := &Session{}
			e.setTunnelLimit(sess, auth.Grant{MaxTunnels: tt.granted})
			if got := int(sess.tunnelLimit.Load()); got != tt.want {
				t.Fatalf("limit = %d, want %d", got, tt.want)
			}
			// A later grant omitting the field must restore the same safe fallback.
			e.setTunnelLimit(sess, auth.Grant{MaxTunnels: 100})
			e.setTunnelLimit(sess, auth.Grant{})
			want := max(tt.configured, 0)
			if want == 0 && e.cfg.Hosted() {
				want = 25
			}
			if got := int(sess.tunnelLimit.Load()); got != want {
				t.Fatalf("recheck limit = %d, want %d", got, want)
			}
		})
	}
}

func TestCapacityHintWhenWorkspaceUsesWholeEdge(t *testing.T) {
	e := &Edge{cfg: &config.Server{MaxSessionsTotal: 64, MaxSessionsPerWorkspace: 64}}
	if got := e.capacityHint("max_sessions_per_workspace"); got != ". The server operator can raise max_sessions_total if memory allows" {
		t.Fatalf("whole edge hint = %q", got)
	}
	e.cfg.MaxSessionsPerWorkspace = 48
	if got := e.capacityHint("max_sessions_per_workspace"); got != ". The server operator can raise max_sessions_per_workspace if memory allows" {
		t.Fatalf("workspace hint = %q", got)
	}
}
