package e2e

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/dynamismlabs/beamd/internal/auth"
	"github.com/dynamismlabs/beamd/internal/client"
	"github.com/dynamismlabs/beamd/internal/config"
)

// testRecheck stands in for the one-minute re-check of a real edge.
const testRecheck = 50 * time.Millisecond

// webApp stands in for the hosted web app's verify-token endpoint.
type webApp struct {
	*httptest.Server
	mu     sync.Mutex
	status int
	body   string
	calls  atomic.Int64
	site   http.Handler // everything under /api/v1, if a test needs it
}

func startWebApp(t *testing.T, body string) *webApp {
	t.Helper()
	app := &webApp{status: http.StatusOK, body: body}
	app.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if app.site != nil && strings.HasPrefix(r.URL.Path, "/api/v1/") {
			app.site.ServeHTTP(w, r)
			return
		}
		if r.URL.Path != "/api/internal/verify-token" {
			http.NotFound(w, r)
			return
		}
		app.calls.Add(1)
		app.mu.Lock()
		status, body := app.status, app.body
		app.mu.Unlock()
		if status == 0 { // drop the connection, as an unreachable app would
			panic(http.ErrAbortHandler)
		}
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(app.Close)
	return app
}

func (a *webApp) answer(status int, body string) {
	a.mu.Lock()
	a.status, a.body = status, body
	a.mu.Unlock()
}

// waitForChecks returns once n more checks have started, so an earlier answer
// can no longer be in flight.
func (a *webApp) waitForChecks(t *testing.T, n int64) {
	t.Helper()
	target := a.calls.Load() + n
	waitFor(t, fmt.Sprintf("%d more credential checks", n), func() bool { return a.calls.Load() >= target })
}

func waitFor(t *testing.T, what string, done func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !done() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func startHostedEdge(t *testing.T, app *webApp) string {
	t.Helper()
	store := auth.NewHTTPStore(app.URL+"/api/internal/verify-token", "secret")
	store.SetTTLs(time.Minute, 20*time.Millisecond) // don't sit out the 5 s a real edge remembers a refusal
	_, edgeAddr := startEdgeStore(t, store, testRecheck,
		func(cfg *config.Server) {
			cfg.MaxTunnelsPerToken = 2
			cfg.AuthDiscovery.VerificationURI = "https://www.beamd.test/device"
			if app.site != nil {
				cfg.AuthDiscovery.DeviceCodeURL = app.URL + "/api/device/code"
				cfg.AuthDiscovery.TokenURL = app.URL + "/api/device/token"
			}
		})
	return edgeAddr
}

// accessLog records what the client reported to the person watching it.
type accessLog struct {
	mu       sync.Mutex
	problems []string
}

func (l *accessLog) add(problem string) {
	l.mu.Lock()
	l.problems = append(l.problems, problem)
	l.mu.Unlock()
}

func (l *accessLog) all() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]string(nil), l.problems...)
}

func connectHosted(t *testing.T, edgeAddr, scope string, retry time.Duration) (*client.Client, *accessLog) {
	t.Helper()
	log := &accessLog{}
	c := connectClientWithOpts(t, edgeAddr, "TOKEN", client.Options{
		HeartbeatInterval: 200 * time.Millisecond,
		RegisterTimeout:   2 * time.Second,
		ReconnectInitial:  10 * time.Millisecond,
		ReconnectMax:      20 * time.Millisecond,
		AccessRetry:       retry,
		Scope:             scope,
		OnAccessChange:    log.add,
	})
	return c, log
}

const accessEnded = `access to workspace "acme" ended: the API key or login was revoked, the workspace is paused, or your access was removed. Check https://www.beamd.test/dashboard`

// Every way the web app can say no definitively cuts the session, and the
// client says why.
func TestAccess_DefiniteRejectionCutsLiveTunnels(t *testing.T) {
	key := `{"kind":"key","slug":"acme","max_tunnels":25}`
	session := `{"kind":"session","user":"a@b.c","scopes":[{"slug":"me","role":"owner"},{"slug":"acme","role":"member"}]}`
	tests := []struct {
		name, scope, before, after string
	}{
		{"key revoked or workspace paused", "", key, `{"slug":""}`},
		{"login revoked", "acme", session, `{"slug":""}`},
		{"login left with no workspaces", "acme", session, `{"kind":"session","user":"a@b.c","scopes":[]}`},
		{"removed from this workspace", "acme", session, `{"kind":"session","user":"a@b.c","scopes":[{"slug":"me","role":"owner"}]}`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			app := startWebApp(t, tt.before)
			edgeAddr := startHostedEdge(t, app)
			c, log := connectHosted(t, edgeAddr, tt.scope, time.Hour)
			if _, err := c.Register("web", startDummyApp(t, "web")); err != nil {
				t.Fatal(err)
			}
			url := "https://web.acme." + testBaseDomain + "/"
			hc := publicHTTPSClient(edgeAddr, "web.acme."+testBaseDomain)
			checkResponse(t, hc, url, "web: GET /\n")

			app.answer(http.StatusOK, tt.after)
			waitFor(t, "the client to report ended access", func() bool { return len(log.all()) > 0 })
			if got := log.all(); len(got) != 1 || got[0] != accessEnded {
				t.Errorf("client reported %q, want one %q", got, accessEnded)
			}
			if got := c.Diagnostics().AccessProblem; got != accessEnded {
				t.Errorf("Diagnostics().AccessProblem = %q", got)
			}
			waitFor(t, "the tunnel to go offline", func() bool {
				resp, err := hc.Get(url)
				if err != nil {
					return false
				}
				_ = resp.Body.Close()
				return resp.StatusCode == http.StatusNotFound
			})

			// No tight loop: with an hour between tries, nothing more is asked.
			time.Sleep(200 * time.Millisecond)
			calls := app.calls.Load()
			time.Sleep(300 * time.Millisecond)
			if got := app.calls.Load(); got != calls {
				t.Errorf("a cut client kept coming back: %d more credential checks", got-calls)
			}
		})
	}
}

// Whatever goes wrong with the web app, live tunnels stay up, and a real
// rejection is still noticed once it answers again.
func TestAccess_WebOutageKeepsTunnelsUp(t *testing.T) {
	outages := []struct {
		name   string
		status int
		body   string
	}{
		{"unreachable", 0, ""},
		{"500", http.StatusInternalServerError, "boom"},
		{"503 with a rejection body", http.StatusServiceUnavailable, `{"slug":""}`},
		{"401 wrong shared secret", http.StatusUnauthorized, `{"error":"unauthorized"}`},
		{"404 wrong URL", http.StatusNotFound, "not found"},
		{"200 with a web page", http.StatusOK, "<html>maintenance</html>"},
		{"200 with nothing to go on", http.StatusOK, `{}`},
		{"200 with a broken scope list", http.StatusOK, `{"kind":"session","scopes":[{}]}`},
	}
	for _, tt := range outages {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			app := startWebApp(t, `{"kind":"key","slug":"acme","max_tunnels":3}`)
			edgeAddr := startHostedEdge(t, app)
			c, log := connectHosted(t, edgeAddr, "", time.Hour)
			port := startDummyApp(t, "web")
			if _, err := c.Register("web", port); err != nil {
				t.Fatal(err)
			}

			app.answer(tt.status, tt.body)
			app.waitForChecks(t, 6)
			checkResponse(t, publicHTTPSClient(edgeAddr, "web.acme."+testBaseDomain),
				"https://web.acme."+testBaseDomain+"/", "web: GET /\n")
			if got := c.Diagnostics(); got.ReconnectCount != 0 || got.AccessProblem != "" {
				t.Fatalf("outage disturbed the client: %+v", got)
			}
			// The last known limit still holds: 3, not the edge's default of 2.
			for _, name := range []string{"b", "c"} {
				if _, err := c.Register(name, port); err != nil {
					t.Fatalf("register %s during the outage: %v", name, err)
				}
			}

			app.answer(http.StatusOK, `{"slug":""}`)
			waitFor(t, "a real rejection after the outage", func() bool { return len(log.all()) == 1 })
		})
	}
}

// A client that connects during an outage is refused with the real reason, and
// one that was connected gets back in by itself when the outage ends.
func TestAccess_ConnectDuringOutage(t *testing.T) {
	app := startWebApp(t, `{"slug":"acme"}`)
	edgeAddr := startHostedEdge(t, app)
	app.answer(http.StatusInternalServerError, "boom")

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	_, err := client.Connect(ctx, edgeAddr, "TOKEN", forceE2EClientTransport(t, client.Options{InsecureSkipVerify: true}))
	want := "auth_unavailable: the edge couldn't check your credentials right now, which is usually temporary. Try again in a minute"
	if err == nil || !strings.Contains(err.Error(), want) {
		t.Fatalf("connect during an outage = %v, want %q", err, want)
	}
}

func TestAccess_RestoredAccessBringsTunnelsBack(t *testing.T) {
	good := `{"kind":"key","slug":"acme"}`
	app := startWebApp(t, good)
	edgeAddr := startHostedEdge(t, app)
	c, log := connectHosted(t, edgeAddr, "", 100*time.Millisecond)
	if _, err := c.Register("web", startDummyApp(t, "web")); err != nil {
		t.Fatal(err)
	}

	app.answer(http.StatusOK, `{"slug":""}`)
	waitFor(t, "the cut", func() bool { return len(log.all()) == 1 })
	app.answer(http.StatusOK, good)
	waitFor(t, "access to come back", func() bool { return len(log.all()) >= 2 })
	if got := log.all(); len(got) != 2 || got[1] != "" {
		t.Errorf("client reported %q, want the problem once and then its end", got)
	}
	host := "web.acme." + testBaseDomain
	hc := publicHTTPSClient(edgeAddr, host)
	waitFor(t, "the tunnel to serve again", func() bool {
		resp, err := hc.Get("https://" + host + "/")
		if err != nil {
			return false
		}
		_ = resp.Body.Close()
		return resp.StatusCode == http.StatusOK
	})
}

// Opening a tunnel while cut off doesn't wait for the slow retry: it tries at
// once, and either works or says what is wrong.
func TestAccess_RegisterWhileCutOff(t *testing.T) {
	app := startWebApp(t, `{"slug":"acme"}`)
	edgeAddr := startHostedEdge(t, app)
	c, log := connectHosted(t, edgeAddr, "", time.Hour)
	port := startDummyApp(t, "web")
	app.answer(http.StatusOK, `{"slug":""}`)
	waitFor(t, "the cut", func() bool { return len(log.all()) == 1 })

	if _, err := c.Register("web", port); err == nil || err.Error() != accessEnded {
		t.Fatalf("register while cut off = %v, want %q", err, accessEnded)
	}
	app.answer(http.StatusOK, `{"slug":"acme"}`)
	waitFor(t, "a register to work after access is restored", func() bool {
		_, err := c.Register("web", port)
		return err == nil
	})
}

// An upgrade applies without reconnecting. A downgrade refuses new tunnels and
// leaves the open ones alone. No max_tunnels means the edge's own limit.
func TestAccess_TunnelLimitFollowsThePlan(t *testing.T) {
	for _, tt := range []struct{ name, body string }{
		{"api key", `{"kind":"key","slug":"acme"%s}`},
		{"user session", `{"kind":"session","scopes":[{"slug":"acme","role":"owner"%s}]}`},
	} {
		t.Run(tt.name, func(t *testing.T) {
			plan := func(limit int) string {
				if limit == 0 {
					return fmt.Sprintf(tt.body, "")
				}
				return fmt.Sprintf(tt.body, fmt.Sprintf(`,"max_tunnels":%d`, limit))
			}
			app := startWebApp(t, plan(1))
			edgeAddr := startHostedEdge(t, app)
			c, _ := connectHosted(t, edgeAddr, "", time.Hour)
			// The limit covers the workspace, not one connection.
			second, _ := connectHosted(t, edgeAddr, "", time.Hour)
			port := startDummyApp(t, "web")

			open := func(c *client.Client, name string) {
				t.Helper()
				if _, err := c.Register(name, port); err != nil {
					t.Fatalf("open %s: %v", name, err)
				}
			}
			refused := func(c *client.Client, name string, open, limit int) {
				t.Helper()
				_, err := c.Register(name, port)
				want := fmt.Sprintf(`over_limit: workspace "acme" has %d open tunnels and its limit is %d. Close one to open another`, open, limit)
				if err == nil || !strings.Contains(err.Error(), want) {
					t.Fatalf("open %s = %v, want %q", name, err, want)
				}
			}
			setPlan := func(limit int) {
				t.Helper()
				app.answer(http.StatusOK, plan(limit))
				app.waitForChecks(t, 6) // both sessions have seen the new answer
			}

			open(c, "a")
			refused(second, "b", 1, 1)

			setPlan(4)
			open(second, "b")
			open(c, "c")
			open(c, "d")
			refused(c, "e", 4, 4)

			setPlan(1)
			for _, name := range []string{"a", "b", "c", "d"} {
				host := name + ".acme." + testBaseDomain
				checkResponse(t, publicHTTPSClient(edgeAddr, host), "https://"+host+"/", "web: GET /\n")
			}
			refused(c, "e", 4, 1)

			setPlan(0) // startHostedEdge configures 2
			refused(c, "e", 4, 2)
			for _, name := range []string{"a", "c", "d"} {
				if err := c.Unregister(name); err != nil {
					t.Fatal(err)
				}
			}
			open(c, "e")
			refused(c, "f", 2, 2)

			if got := c.Diagnostics().ReconnectCount + second.Diagnostics().ReconnectCount; got != 0 {
				t.Errorf("plan changes caused %d reconnects", got)
			}
		})
	}
}

// The checks are spread over the interval instead of arriving together.
func TestAccess_RechecksAreSpreadOut(t *testing.T) {
	const clients, interval = 20, 2 * time.Second
	var mu sync.Mutex
	seen := map[int]int{} // checks by tenth of the interval
	var started atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if at := started.Load(); at != 0 {
			mu.Lock()
			seen[int(time.Since(time.Unix(0, at))/(interval/10))]++
			mu.Unlock()
		}
		_ = json.NewEncoder(w).Encode(map[string]string{"slug": "acme"})
	}))
	t.Cleanup(srv.Close)
	_, edgeAddr := startEdgeStore(t, auth.NewHTTPStore(srv.URL, ""), interval, nil)
	for range clients {
		connectClient(t, edgeAddr, "TOKEN")
	}
	started.Store(time.Now().UnixNano())
	time.Sleep(interval)

	mu.Lock()
	defer mu.Unlock()
	total := 0
	for tenth, n := range seen {
		total += n
		if n > clients/2 {
			t.Errorf("%d of %d checks landed in tenth %d of the interval", n, clients, tenth)
		}
	}
	if total < clients/2 {
		t.Errorf("only %d checks for %d clients in one interval", total, clients)
	}
}

// One workspace can't take every client slot, and what it is told says what to
// do about it.
func TestCapacity_WorkspaceClientLimit(t *testing.T) {
	_, edgeAddr := startEdgeCfg(t, map[string]string{"T1": "acme", "T2": "quiet"}, func(cfg *config.Server) {
		cfg.MaxSessionsTotal, cfg.MaxSessionsPerWorkspace = 3, 2
	})
	connect := func(token string) error {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		c, err := client.Connect(ctx, edgeAddr, token, forceE2EClientTransport(t, client.Options{InsecureSkipVerify: true}))
		if err == nil {
			t.Cleanup(func() { _ = c.Close() })
		}
		return err
	}
	for range 2 {
		if err := connect("T1"); err != nil {
			t.Fatal(err)
		}
	}
	want := `over_limit: workspace "acme" already has 2 connected clients, its limit. Stop one, or open tunnels with "beamd open -d" so they share one connection. The server operator can raise max_sessions_per_workspace if memory allows`
	if err := connect("T1"); err == nil || !strings.Contains(err.Error(), want) {
		t.Errorf("third client of a workspace = %v, want %q", err, want)
	}
	if err := connect("T2"); err != nil {
		t.Errorf("another workspace was locked out: %v", err)
	}
	want = "over_limit: the edge has no room for another client right now. Try again in a minute. The server operator can raise max_sessions_total if memory allows"
	if err := connect("T2"); err == nil || !strings.Contains(err.Error(), want) {
		t.Errorf("client over the edge's total = %v, want %q", err, want)
	}
}

// During a rename, the web app still lists the old slug for a login. The key
// names the new slug. Clients using either name share the workspace's limits.
func TestAccess_RenameSharesWorkspaceLimits(t *testing.T) {
	const login = `{"kind":"session","scopes":[
		{"slug":"me","workspace_id":"personal","max_tunnels":1},
		{"slug":"acmeinc","workspace_id":"team","max_tunnels":1},
		{"slug":"acme","workspace_id":"team","max_tunnels":1}
	]}`
	app := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct{ Token string }
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Error(err)
			return
		}
		if req.Token == "KEY" {
			fmt.Fprint(w, `{"kind":"key","slug":"acmeinc","workspace_id":"team","max_tunnels":1}`)
			return
		}
		fmt.Fprint(w, login)
	}))
	t.Cleanup(app.Close)
	store := auth.NewHTTPStore(app.URL, "secret")
	_, addr := startEdgeStore(t, store, testRecheck, func(cfg *config.Server) {
		cfg.MaxSessionsPerWorkspace = 2
	})

	old, _ := connectHosted(t, addr, "acme", time.Hour)
	port := startDummyApp(t, "web")
	if _, err := old.Register("one", port); err != nil {
		t.Fatal(err)
	}

	key := connectClient(t, addr, "KEY")
	if _, err := key.Register("two", port); err == nil || !strings.Contains(err.Error(), "over_limit") {
		t.Errorf("second tunnel via the primary slug = %v, want over_limit", err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	extra, err := client.Connect(ctx, addr, "TOKEN", forceE2EClientTransport(t, client.Options{
		Scope: "acmeinc", InsecureSkipVerify: true,
	}))
	if err == nil {
		_ = extra.Close()
	}
	if err == nil || !strings.Contains(err.Error(), "over_limit") {
		t.Errorf("third client via the primary slug = %v, want over_limit", err)
	}
	personal, _ := connectHosted(t, addr, "me", time.Hour)
	if _, err := personal.Register("mine", port); err != nil {
		t.Fatalf("unrelated workspace lost its slot: %v", err)
	}
}

// The same omitted grant means no tunnel quota locally and a conservative
// fallback remotely. Exercise real registration, not just the resolved number.
func TestTunnelQuota_UnlimitedSelfHostedAndSafeHostedFallback(t *testing.T) {
	port := startDummyApp(t, "quota")
	t.Run("self hosted", func(t *testing.T) {
		_, addr := startEdgeCfg(t, map[string]string{"T": "acme"}, func(cfg *config.Server) { cfg.MaxTunnelsPerToken = 0 })
		c := connectClient(t, addr, "T")
		for i := range 30 {
			if _, err := c.Register(fmt.Sprintf("t%d", i), port); err != nil {
				t.Fatalf("tunnel %d: %v", i, err)
			}
		}
	})
	t.Run("hosted omitted max_tunnels", func(t *testing.T) {
		app := startWebApp(t, `{"slug":"acme"}`)
		store := auth.NewHTTPStore(app.URL+"/api/internal/verify-token", "fixture")
		_, addr := startEdgeStore(t, store, testRecheck, func(cfg *config.Server) {
			cfg.TokenStore = app.URL + "/api/internal/verify-token"
			cfg.MaxTunnelsPerToken = 0
		})
		c := connectClient(t, addr, "T")
		for i := range 25 {
			if _, err := c.Register(fmt.Sprintf("t%d", i), port); err != nil {
				t.Fatalf("tunnel %d: %v", i, err)
			}
		}
		app.waitForChecks(t, 2)
		if _, err := c.Register("excess", port); err == nil || !strings.Contains(err.Error(), "its limit is 25") {
			t.Fatalf("26th tunnel = %v", err)
		}
	})
}
