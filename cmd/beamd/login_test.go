package main

import (
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/dynamismlabs/beamd/internal/config"
	"github.com/dynamismlabs/beamd/internal/devicecode"
	"github.com/dynamismlabs/beamd/internal/localapp"
)

// fakeWebApp hands out logins and approves them once approved is set.
func fakeWebApp(t *testing.T) (server string, approved *atomic.Bool, started *atomic.Int64) {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	t.Setenv("BROWSER", "none")
	approved, started = &atomic.Bool{}, &atomic.Int64{}
	redeemed := &atomic.Bool{}
	mux := http.NewServeMux()
	srv := httptest.NewTLSServer(mux)
	t.Cleanup(srv.Close)
	mux.HandleFunc("/.well-known/beam-auth", func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(devicecode.Discovery{
			DeviceCodeURL: srv.URL + "/code", TokenURL: srv.URL + "/token", VerificationURI: srv.URL + "/device",
		})
	})
	mux.HandleFunc("/code", func(w http.ResponseWriter, _ *http.Request) {
		started.Add(1)
		_ = json.NewEncoder(w).Encode(devicecode.DeviceCodeResponse{
			DeviceCode: "dc", UserCode: "ABCD-2345", ExpiresIn: 1800, Interval: 1,
			VerificationURIComplete: srv.URL + "/device?user_code=ABCD-2345",
		})
	})
	mux.HandleFunc("/token", func(w http.ResponseWriter, r *http.Request) {
		var asked struct {
			DeviceCode string `json:"device_code"`
		}
		_ = json.NewDecoder(r.Body).Decode(&asked)
		switch {
		case asked.DeviceCode == "from-the-website":
			_ = json.NewEncoder(w).Encode(devicecode.TokenResponse{
				AccessToken: "one-time", Edge: "edge.example.com",
				Scopes: []devicecode.Scope{{Slug: "acme", Role: "owner"}},
			})
		case asked.DeviceCode != "dc":
			_ = json.NewEncoder(w).Encode(devicecode.TokenResponse{Error: "expired_token"})
		case !approved.Load():
			_ = json.NewEncoder(w).Encode(devicecode.TokenResponse{Error: "authorization_pending"})
		case redeemed.Swap(true):
			_ = json.NewEncoder(w).Encode(devicecode.TokenResponse{Error: "expired_token"})
		default:
			_ = json.NewEncoder(w).Encode(devicecode.TokenResponse{
				AccessToken: "tok", Edge: "edge.example.com",
				Scopes: []devicecode.Scope{{Slug: "acme", Role: "owner"}},
			})
		}
	})
	return strings.TrimPrefix(srv.URL, "https://"), approved, started
}

// A coding agent sees nothing until its command ends, so the command has to end
// with the link, and running it again has to pick the login up.
func TestApprove_FinishesInALaterCommand(t *testing.T) {
	server, approved, started := fakeWebApp(t)

	for range 2 {
		acct, prompt, err := approve(server, true, "open your link")
		if err != nil || acct != nil {
			t.Fatalf("approve = (%+v, %v), want it to wait for a person", acct, err)
		}
		for _, want := range []string{"/device?user_code=ABCD-2345", "shows ABCD-2345", "30 more minutes", "run this same command again"} {
			if !strings.Contains(prompt, want) {
				t.Errorf("prompt doesn't say %q:\n%s", want, prompt)
			}
		}
	}
	if n := started.Load(); n != 1 {
		t.Errorf("started %d logins, want both commands to share one link", n)
	}

	approved.Store(true)
	acct, _, err := approve(server, true, "open your link")
	if err != nil || acct == nil {
		t.Fatalf("approve after the approval = (%+v, %v)", acct, err)
	}
	if acct.Server != "edge.example.com:443" || acct.Token != "tok" || acct.DefaultScope != "acme" {
		t.Errorf("account = %+v", acct)
	}
	if loadPending(server) != nil {
		t.Error("the finished login is still waiting on disk")
	}
}

// Someone who copied a command with a code from the website was logged in there,
// so nobody has to approve anything.
func TestMustApprove_TakesACodeFromTheWebsite(t *testing.T) {
	server, _, started := fakeWebApp(t)
	if _, _, err := approve(server, true, "open your link"); err != nil { // an earlier try, never approved
		t.Fatal(err)
	}
	acct := mustApprove(server, "open your link", "from-the-website", true)
	if acct == nil || acct.Token != "one-time" || acct.DefaultScope != "acme" || acct.Server != "edge.example.com:443" {
		t.Fatalf("account = %+v", acct)
	}
	if n := started.Load(); n != 1 {
		t.Errorf("asked for %d approvals, want none for the code", n-1)
	}
	if loadPending(server) != nil {
		t.Error("the earlier login is still waiting on disk")
	}
}

// A code that was used or is too old isn't a dead end.
func TestMustApprove_FallsBackToAnApproval(t *testing.T) {
	server, approved, _ := fakeWebApp(t)
	if _, _, err := approve(server, true, "open your link"); err != nil {
		t.Fatal(err)
	}
	approved.Store(true)
	if acct := mustApprove(server, "open your link", "used-already", true); acct == nil || acct.Token != "tok" {
		t.Errorf("account = %+v, want the approved one", acct)
	}
}

// Any command finishes an approved login, so `beamd whoami` doesn't say "not
// logged in" to someone who just approved it. The login page and the edge can
// have different addresses, so --server has to work with either.
func TestResolveContext_FinishesAnApprovedLogin(t *testing.T) {
	for _, viaFlag := range []bool{false, true} {
		server, approved, _ := fakeWebApp(t)
		t.Setenv("BEAMD_DEFAULT_HOST", server)
		t.Setenv("BEAMD_SERVER", "")
		t.Chdir(t.TempDir())
		none, asked := "", ""
		if viaFlag {
			asked = server
		}
		flags := &clientFlags{server: &asked, scope: &none, config: &none}

		if rc := resolveContext(flags); rc.Client != nil || rc.loginServer != server {
			t.Fatalf("context = %+v, want one that needs a login on %s", rc, server)
		}
		if _, _, err := approve(server, true, "open your link"); err != nil {
			t.Fatal(err)
		}
		if rc := resolveContext(flags); rc.Client != nil {
			t.Fatal("logged in before anyone approved it")
		}
		approved.Store(true)
		rc := resolveContext(flags)
		if rc.Client == nil || rc.Client.Token != "tok" || rc.Scope != "acme" {
			t.Fatalf("--server=%q: context = %+v, want the approved account", asked, rc)
		}
	}
}

// The command that waits can lose the race for the token to one that ran
// meanwhile. The login worked, so it goes on with that account.
func TestApprove_AcceptsALoginAnotherCommandFinished(t *testing.T) {
	server, approved, _ := fakeWebApp(t)
	if _, _, err := approve(server, true, "open your link"); err != nil {
		t.Fatal(err)
	}
	waiting := loadPending(server)
	approved.Store(true)
	if finishPendingLogin(server) == nil {
		t.Fatal("the other command didn't finish the login")
	}
	if _, err := waiting.Wait(t.Context(), loginClient(true)); err == nil {
		t.Fatal("the token was handed out twice")
	}
	if acct := currentAccount(); acct == nil || acct.Token != "tok" {
		t.Errorf("current account = %+v", acct)
	}
}

func TestPending_IsForOneServerOnly(t *testing.T) {
	server, _, _ := fakeWebApp(t)
	if _, _, err := approve(server, true, "log in"); err != nil {
		t.Fatal(err)
	}
	if loadPending("other.example.com:443") != nil {
		t.Error("a login for one server was offered for another")
	}
	if config.AccountExists(server) {
		t.Error("an unapproved login left an account behind")
	}
}

func TestCheckApp(t *testing.T) {
	serve := func(h http.HandlerFunc) int {
		srv := httptest.NewServer(h)
		t.Cleanup(srv.Close)
		return srv.Listener.Addr().(*net.TCPAddr).Port
	}
	const host = "web-acme.beamd.run"

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	closed := ln.Addr().(*net.TCPAddr).Port
	_ = ln.Close()
	if got := checkApp(localapp.Listener{Port: closed}, host); !strings.Contains(got, "nothing is answering") {
		t.Errorf("no app: %q", got)
	}

	var asked string
	ok := serve(func(w http.ResponseWriter, r *http.Request) { asked = r.Host })
	if got := checkApp(localapp.Listener{Port: ok}, host); got != "" {
		t.Errorf("working app: %q", got)
	}
	if asked != host {
		t.Errorf("asked for %q, want the link's name like a visitor", asked)
	}

	vite := serve(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write([]byte(`Blocked request. This host ("` + r.Host + `") is not allowed.`))
	})
	if got := checkApp(localapp.Listener{Port: vite}, host); !strings.Contains(got, "\n  beamd run") {
		t.Errorf("Vite: %q", got)
	}

	private := serve(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusForbidden) })
	if got := checkApp(localapp.Listener{Port: private}, host); got != "" {
		t.Errorf("an app's own 403: %q", got)
	}
}
