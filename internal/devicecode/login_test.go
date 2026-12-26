package devicecode

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestDiscover_OSSReturnsEmptyDiscovery(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/.well-known/beam-auth", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("{}"))
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()

	d, err := Discover(context.Background(), http.DefaultClient, srv.URL)
	if err != nil {
		t.Fatalf("Discover: %v", err)
	}
	if d != nil {
		t.Errorf("expected nil discovery for empty body, got %+v", d)
	}
}

func TestDiscover_HostedReturnsURLs(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/.well-known/beam-auth", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(Discovery{
			DeviceCodeURL:   "https://app.example.com/api/device/code",
			TokenURL:        "https://app.example.com/api/device/token",
			VerificationURI: "https://app.example.com/device",
		})
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()

	d, err := Discover(context.Background(), http.DefaultClient, srv.URL)
	if err != nil {
		t.Fatalf("Discover: %v", err)
	}
	if d == nil {
		t.Fatal("expected non-nil discovery")
	}
	if d.DeviceCodeURL == "" || d.TokenURL == "" {
		t.Errorf("missing URLs: %+v", d)
	}
}

func TestLogin_FullFlow(t *testing.T) {
	const finalToken = "tok-XYZ"
	const userCode = "WXYZ-7K9P"

	var polls atomic.Int64
	mux := http.NewServeMux()

	mux.HandleFunc("/api/device/code", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(DeviceCodeResponse{
			DeviceCode: "dc-internal-7", UserCode: userCode,
			VerificationURIComplete: "http://" + r.Host + "/device?user_code=" + userCode,
			ExpiresIn:               30, Interval: 1,
		})
	})

	mux.HandleFunc("/api/device/token", func(w http.ResponseWriter, r *http.Request) {
		n := polls.Add(1)
		if n < 2 {
			_ = json.NewEncoder(w).Encode(TokenResponse{Error: "authorization_pending"})
			return
		}
		_ = json.NewEncoder(w).Encode(TokenResponse{
			AccessToken: finalToken,
			Edge:        "edge.example.com",
			Scopes:      []Scope{{Slug: "trey", Role: "owner"}, {Slug: "acme", Role: "member"}},
		})
	})

	srv := httptest.NewServer(mux)
	defer srv.Close()

	disc := &Discovery{
		DeviceCodeURL:   srv.URL + "/api/device/code",
		TokenURL:        srv.URL + "/api/device/token",
		VerificationURI: srv.URL + "/device",
	}

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	p, err := Start(ctx, http.DefaultClient, disc)
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	if p.UserCode != userCode || p.URL != srv.URL+"/device?user_code="+userCode || !p.URLHasCode {
		t.Errorf("pending = %+v, want the link with the code in it", p)
	}
	if _, err := p.Poll(ctx, http.DefaultClient); !errors.Is(err, ErrPending) {
		t.Fatalf("first poll: err = %v, want ErrPending", err)
	}
	res, err := p.Wait(ctx, http.DefaultClient)
	if err != nil {
		t.Fatalf("Wait: %v", err)
	}
	if res.Token != finalToken {
		t.Errorf("token = %q, want %q", res.Token, finalToken)
	}
	if res.Edge != "edge.example.com" {
		t.Errorf("edge = %q, want edge.example.com (assigned by login)", res.Edge)
	}
	if len(res.Scopes) != 2 || res.Scopes[0].Slug != "trey" || res.Scopes[1].Slug != "acme" {
		t.Errorf("scopes = %+v, want [trey, acme]", res.Scopes)
	}
}

func TestLogin_AccessDeniedFailsImmediately(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/api/device/code", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(DeviceCodeResponse{
			DeviceCode: "dc", UserCode: "X-Y", ExpiresIn: 60, Interval: 1,
		})
	})
	mux.HandleFunc("/api/device/token", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(TokenResponse{Error: "access_denied"})
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()

	disc := &Discovery{
		DeviceCodeURL:   srv.URL + "/api/device/code",
		TokenURL:        srv.URL + "/api/device/token",
		VerificationURI: srv.URL + "/device",
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	p, err := Start(ctx, http.DefaultClient, disc)
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	if p.URL != srv.URL+"/device" || p.URLHasCode {
		t.Errorf("pending = %+v, want the plain link from an older web app", p)
	}
	_, err = p.Wait(ctx, http.DefaultClient)
	if err == nil {
		t.Fatal("expected error on access_denied")
	}
	if !strings.Contains(err.Error(), "denied") {
		t.Errorf("err = %v, want 'denied'", err)
	}
}

func TestNormalizeDiscoveryURL(t *testing.T) {
	cases := []struct{ in, want string }{
		{"tunnel.example.com:443", "https://tunnel.example.com:443/.well-known/beam-auth"},
		{"tunnel.example.com", "https://tunnel.example.com:443/.well-known/beam-auth"},
		{"https://tunnel.example.com", "https://tunnel.example.com/.well-known/beam-auth"},
		{"http://localhost:8443", "http://localhost:8443/.well-known/beam-auth"},
	}
	for _, c := range cases {
		if got := normalizeDiscoveryURL(c.in); got != c.want {
			t.Errorf("normalizeDiscoveryURL(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}

func TestPoll_KeepsWaitingWhenTheServerIsUnreachable(t *testing.T) {
	p := &Pending{TokenURL: "http://127.0.0.1:1/api/device/token", DeviceCode: "dc", Interval: 1}
	if _, err := p.Poll(context.Background(), http.DefaultClient); !errors.Is(err, ErrPending) {
		t.Errorf("err = %v, want ErrPending so a network blip doesn't end the login", err)
	}
}
