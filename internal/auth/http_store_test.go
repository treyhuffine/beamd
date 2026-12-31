package auth

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"
)

func TestHTTPStore_ValidToken(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer s3cret" {
			http.Error(w, "bad secret", http.StatusUnauthorized)
			return
		}
		var body struct{ Token string }
		_ = json.NewDecoder(r.Body).Decode(&body)
		if body.Token == "T1" {
			_ = json.NewEncoder(w).Encode(map[string]string{"slug": "turing"})
			return
		}
		http.Error(w, "not found", http.StatusNotFound)
	}))
	defer srv.Close()

	s := NewHTTPStore(srv.URL, "s3cret")
	got, err := s.Resolve(t.Context(), "T1", "")
	if err != nil || got.Slug != "turing" {
		t.Errorf("Resolve(T1) = (%+v, %v); want (turing, true)", got, err)
	}
	if got, err := s.Resolve(t.Context(), "garbage", ""); err == nil {
		t.Errorf("Resolve(garbage) = (%+v, %v); want (_, false)", got, err)
	}
}

func TestHTTPStore_BadSecretRejected(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer good" {
			http.Error(w, "bad secret", http.StatusUnauthorized)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]string{"slug": "turing"})
	}))
	defer srv.Close()

	s := NewHTTPStore(srv.URL, "wrong")
	if _, err := s.Resolve(t.Context(), "T1", ""); err == nil {
		t.Error("wrong secret should fail Resolve")
	}
}

func TestHTTPStore_CachesPositiveResult(t *testing.T) {
	var calls atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		_ = json.NewEncoder(w).Encode(map[string]string{"slug": "turing"})
	}))
	defer srv.Close()

	s := NewHTTPStore(srv.URL, "")
	for i := 0; i < 5; i++ {
		got, err := s.Resolve(t.Context(), "T1", "")
		if err != nil || got.Slug != "turing" {
			t.Fatalf("iter %d: Resolve = (%+v, %v)", i, got, err)
		}
	}
	if got := calls.Load(); got != 1 {
		t.Errorf("expected 1 verify call (cached), got %d", got)
	}
}

func TestHTTPStore_CachesNegativeResult(t *testing.T) {
	var calls atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		http.Error(w, "not found", http.StatusNotFound)
	}))
	defer srv.Close()

	s := NewHTTPStore(srv.URL, "")
	s.SetTTLs(time.Hour, time.Hour) // long enough to verify reuse
	for i := 0; i < 3; i++ {
		if _, err := s.Resolve(t.Context(), "missing", ""); err == nil {
			t.Fatalf("Resolve(missing) should be false")
		}
	}
	if got := calls.Load(); got != 1 {
		t.Errorf("expected 1 verify call (neg-cached), got %d", got)
	}
}

func TestHTTPStore_TransientErrorNotCached(t *testing.T) {
	var calls atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		http.Error(w, "boom", http.StatusInternalServerError)
	}))
	defer srv.Close()

	s := NewHTTPStore(srv.URL, "")
	for i := 0; i < 3; i++ {
		if _, err := s.Resolve(t.Context(), "T1", ""); err == nil {
			t.Fatal("500 should not authorize")
		}
	}
	if got := calls.Load(); got != 3 {
		t.Errorf("expected 3 verify calls (no caching on 5xx), got %d", got)
	}
}

// A user-session response carries a scope SET: an empty request resolves to
// the first (default/personal) scope, a member scope is allowed, a non-member
// is rejected — and one verify call serves all of them (cached set).
func TestHTTPStore_SessionScopeSet(t *testing.T) {
	var calls atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"kind": "session",
			"user": "trey@example.com",
			"scopes": []map[string]string{
				{"slug": "trey", "role": "owner"},
				{"slug": "acme", "role": "member"},
			},
		})
	}))
	defer srv.Close()

	s := NewHTTPStore(srv.URL, "")

	if got, err := s.Resolve(t.Context(), "SESS", ""); err != nil || got.Slug != "trey" {
		t.Errorf("Resolve(SESS, \"\") = (%+v, %v); want (trey, true) — default is first scope", got, err)
	}
	if got, err := s.Resolve(t.Context(), "SESS", "acme"); err != nil || got.Slug != "acme" {
		t.Errorf("Resolve(SESS, acme) = (%+v, %v); want (acme, true)", got, err)
	}
	if _, err := s.Resolve(t.Context(), "SESS", "other"); err == nil {
		t.Error("Resolve(SESS, other) should reject — not a member of that scope")
	}
	if got := calls.Load(); got != 1 {
		t.Errorf("expected 1 verify call for the session (set cached), got %d", got)
	}
}

// A session with NO scopes must reject. This is the edge-side guarantee the
// hosted "verify your email to claim a username" gate relies on: an
// authenticated user who hasn't claimed a scope (no personal workspace) can't
// open tunnels, because verify-token returns an empty scope set.
func TestHTTPStore_SessionWithNoScopesRejects(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"kind": "session", "user": "trey@example.com", "scopes": []map[string]string{},
		})
	}))
	defer srv.Close()

	s := NewHTTPStore(srv.URL, "")
	if _, err := s.Resolve(t.Context(), "SESS", ""); err == nil {
		t.Error("session with empty scopes must reject (no claimed scope → no tunnels)")
	}
	if _, err := s.Resolve(t.Context(), "SESS", "anything"); err == nil {
		t.Error("session with empty scopes must reject for any requested scope")
	}
}

// A bare {slug} (no kind) stays back-compatible: it's a single-scope key.
func TestHTTPStore_BareSlugIsSingleScope(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]string{"slug": "turing"})
	}))
	defer srv.Close()

	s := NewHTTPStore(srv.URL, "")
	if got, err := s.Resolve(t.Context(), "T1", ""); err != nil || got.Slug != "turing" {
		t.Errorf("bare slug, empty scope = (%+v, %v); want (turing, true)", got, err)
	}
	if got, err := s.Resolve(t.Context(), "T1", "turing"); err != nil || got.Slug != "turing" {
		t.Errorf("bare slug, matching scope = (%+v, %v); want (turing, true)", got, err)
	}
	if _, err := s.Resolve(t.Context(), "T1", "elsewhere"); err == nil {
		t.Error("bare slug, mismatched scope should reject")
	}
}

// The cache is keyed by attacker-supplied tokens pre-auth, so it must stay
// bounded no matter how many distinct tokens get sprayed at the edge.
func TestHTTPStore_CacheStaysBounded(t *testing.T) {
	// A real negative answer lets the HTTP client reuse the connection.
	s, _ := answering(t, http.StatusOK, `{"slug":""}`)
	// Long TTLs so nothing expires during the test — forcing the hard-cap
	// eviction path, not just the expired sweep.
	s.SetTTLs(time.Hour, time.Hour)

	for i := 0; i < httpStoreCacheMax*2; i++ {
		if _, err := s.Resolve(t.Context(), fmt.Sprintf("sprayed-token-%d", i), ""); !errors.Is(err, ErrRejected) {
			t.Fatalf("lookup %d = %v, want ErrRejected", i, err)
		}
	}

	s.mu.Lock()
	n := len(s.cache)
	s.mu.Unlock()
	if n > httpStoreCacheMax {
		t.Errorf("cache grew to %d entries, cap is %d", n, httpStoreCacheMax)
	}
}

// Expired entries are preferred for eviction so live results survive a spray.
func TestHTTPStore_EvictionPrefersExpired(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]string{"slug": "turing"})
	}))
	defer srv.Close()

	s := NewHTTPStore(srv.URL, "")
	s.SetTTLs(time.Hour, time.Hour)
	if _, err := s.Resolve(t.Context(), "live-token", ""); err != nil {
		t.Fatal("live token should resolve")
	}

	// Fill the rest of the cache with entries that are already expired.
	s.mu.Lock()
	for i := 0; i < httpStoreCacheMax; i++ {
		s.cache[fmt.Sprintf("expired-%d", i)] = httpStoreCacheEntry{
			result:  httpStoreResult{err: ErrRejected},
			expires: time.Now().Add(-time.Minute),
		}
	}
	s.mu.Unlock()

	// The insert that overflows the cap must sweep the expired spray, not the
	// live entry.
	s.Resolve(t.Context(), "one-more", "")

	s.mu.Lock()
	_, liveSurvived := s.cache["live-token"]
	n := len(s.cache)
	s.mu.Unlock()
	if !liveSurvived {
		t.Error("live entry was evicted while expired entries existed")
	}
	if n > httpStoreCacheMax {
		t.Errorf("cache size %d exceeds cap %d after eviction", n, httpStoreCacheMax)
	}
}

// answering serves one fixed response and counts the calls.
func answering(t *testing.T, status int, body string) (*HTTPStore, *atomic.Int64) {
	t.Helper()
	calls := &atomic.Int64{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(srv.Close)
	return NewHTTPStore(srv.URL, "s3cret"), calls
}

// Only a well-formed 200 says anything about the token. Everything else must
// come back as unavailable, or a web outage would cut live tunnels.
func TestHTTPStore_TellsRejectionsFromOutages(t *testing.T) {
	tests := []struct {
		name   string
		status int
		body   string
		want   error
	}{
		{"empty slug", 200, `{"slug":""}`, ErrRejected},
		{"empty slug with kind", 200, `{"kind":"key","slug":""}`, ErrRejected},
		{"empty scopes", 200, `{"kind":"session","scopes":[]}`, ErrRejected},
		{"bare empty scopes", 200, `{"scopes":[]}`, ErrRejected},
		{"empty slug and empty scopes", 200, `{"slug":"","scopes":[]}`, ErrRejected},
		{"scope missing", 200, `{"kind":"session","scopes":[{"slug":"other"}]}`, ErrRejected},
		{"accepted key", 200, `{"kind":"key","slug":"acme"}`, nil},
		{"accepted scope", 200, `{"kind":"session","scopes":[{"slug":"me"},{"slug":"acme"}]}`, nil},
		{"wrong shared secret", 401, `{"slug":""}`, ErrUnavailable},
		{"wrong URL", 404, `{"slug":""}`, ErrUnavailable},
		{"rate limited", 429, `{"slug":""}`, ErrUnavailable},
		{"server error", 500, `{"slug":""}`, ErrUnavailable},
		{"no content", 204, ``, ErrUnavailable},
		{"empty body", 200, ``, ErrUnavailable},
		{"cut-off body", 200, `{"slug":"`, ErrUnavailable},
		{"web page", 200, `<html></html>`, ErrUnavailable},
		{"empty object", 200, `{}`, ErrUnavailable},
		{"broken scope", 200, `{"kind":"session","scopes":[{}]}`, ErrUnavailable},
		{"partial scope set", 200, `{"scopes":[{"slug":"other"},null]}`, ErrUnavailable},
		{"session missing scopes", 200, `{"kind":"session","slug":""}`, ErrUnavailable},
		{"invalid key", 200, `{"kind":"key","scopes":[]}`, ErrUnavailable},
		{"unknown kind", 200, `{"kind":"error","slug":""}`, ErrUnavailable},
		{"conflicting workspace", 200, `{"slug":"acme","scopes":[{"slug":"other"}]}`, ErrUnavailable},
		{"trailing junk", 200, `{"slug":""}error`, ErrUnavailable},
		{"null slug", 200, `{"slug":null}`, ErrUnavailable},
		{"error object", 200, `{"error":"database is down"}`, ErrUnavailable},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s, _ := answering(t, tt.status, tt.body)
			for name, check := range map[string]func() (Grant, error){
				"Resolve": func() (Grant, error) { return s.Resolve(t.Context(), "T", "acme") },
				"Recheck": func() (Grant, error) { return s.Recheck(t.Context(), "T", "acme") },
			} {
				grant, err := check()
				if !errors.Is(err, tt.want) {
					t.Errorf("%s error = %v, want %v", name, err, tt.want)
				}
				if err == nil && grant.Slug != "acme" {
					t.Errorf("%s = %+v, want slug acme", name, grant)
				}
			}
		})
	}
}

func TestHTTPStore_UnreachableIsUnavailable(t *testing.T) {
	srv := httptest.NewServer(http.NotFoundHandler())
	srv.Close()
	if _, err := NewHTTPStore(srv.URL, "").Recheck(t.Context(), "T", "acme"); !errors.Is(err, ErrUnavailable) {
		t.Errorf("Recheck against a closed port = %v, want ErrUnavailable", err)
	}
}

func TestHTTPStore_MaxTunnels(t *testing.T) {
	tests := []struct {
		name, body, scope string
		want              int
	}{
		{"key", `{"kind":"key","slug":"acme","max_tunnels":25}`, "", 25},
		{"key without a limit", `{"kind":"key","slug":"acme"}`, "", 0},
		{"key with a zero limit", `{"kind":"key","slug":"acme","max_tunnels":0}`, "", 0},
		{"key with a negative limit", `{"kind":"key","slug":"acme","max_tunnels":-1}`, "", 0},
		{"default scope", `{"kind":"session","scopes":[{"slug":"me","max_tunnels":25},{"slug":"acme","max_tunnels":1000}]}`, "", 25},
		{"named scope", `{"kind":"session","scopes":[{"slug":"me","max_tunnels":25},{"slug":"acme","max_tunnels":1000}]}`, "acme", 1000},
		{"scope without a limit", `{"kind":"session","scopes":[{"slug":"me","max_tunnels":25},{"slug":"acme"}]}`, "acme", 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s, _ := answering(t, 200, tt.body)
			got, err := s.Resolve(t.Context(), "T", tt.scope)
			if err != nil || got.MaxTunnels != tt.want {
				t.Errorf("Resolve = %+v, %v, want MaxTunnels %d", got, err, tt.want)
			}
		})
	}
}

func TestHTTPStore_PassesOnNoticesAndReasons(t *testing.T) {
	const sessions = `{"kind":"session","scopes":[{"slug":"acme","notice":"running low"},{"slug":"bigco"}],
		"refused":[{"slug":"me","reason":"ran out"}]}`
	const nothing = `{"kind":"session","scopes":[],"refused":[{"slug":"me","reason":"ran out"}]}`
	tests := []struct {
		name, body, scope string
		notice, reason    string // reason "-" is a rejection without one
	}{
		{"key", `{"kind":"key","slug":"me","notice":"running low"}`, "", "running low", ""},
		{"key refused", `{"slug":"","refused":[{"slug":"me","reason":"ran out"}]}`, "", "", "ran out"},
		{"key refused after a rename", `{"slug":"","refused":[{"slug":"me","reason":"ran out"}]}`, "oldname", "", "ran out"},
		{"scope with a notice", sessions, "acme", "running low", ""},
		{"scope without one", sessions, "bigco", "", ""},
		{"scope refused", sessions, "me", "", "ran out"},
		{"someone else's scope", sessions, "stranger", "", "-"},
		{"only scope refused", nothing, "me", "", "ran out"},
		{"only scope refused, by default", nothing, "", "", "ran out"},
		{"nothing at all", `{"kind":"session","scopes":[]}`, "", "", "-"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s, _ := answering(t, 200, tt.body)
			for name, check := range map[string]func() (Grant, error){
				"Resolve": func() (Grant, error) { return s.Resolve(t.Context(), "T", tt.scope) },
				"Recheck": func() (Grant, error) { return s.Recheck(t.Context(), "T", tt.scope) },
			} {
				grant, err := check()
				if grant.Notice != tt.notice {
					t.Errorf("%s notice = %q, want %q", name, grant.Notice, tt.notice)
				}
				reason := ""
				if refusal := (*Refusal)(nil); errors.As(err, &refusal) {
					reason = refusal.Reason
				} else if err != nil {
					reason = "-"
				}
				if reason != tt.reason || (err != nil) != errors.Is(err, ErrRejected) {
					t.Errorf("%s error = %v, want reason %q", name, err, tt.reason)
				}
			}
		})
	}
}

// A renamed workspace's key names the new slug. The key is still good, so the
// tunnels open under the old name stay.
func TestHTTPStore_RecheckAcceptsARenamedWorkspace(t *testing.T) {
	s, _ := answering(t, 200, `{"kind":"key","slug":"new-name","max_tunnels":7}`)
	if got, err := s.Recheck(t.Context(), "T", "old-name"); err != nil || got.MaxTunnels != 7 {
		t.Errorf("Recheck after a rename = %+v, %v, want the key accepted with its limit", got, err)
	}
	if _, err := s.Resolve(t.Context(), "T", "old-name"); !errors.Is(err, ErrRejected) {
		t.Errorf("a new connection asking for the old name = %v, want ErrRejected", err)
	}
}

// Recheck must ask the web app every time, and what it learns must replace the
// cached answer: otherwise a client that was just cut would be let back in.
func TestHTTPStore_RecheckBypassesAndCorrectsTheCache(t *testing.T) {
	var status atomic.Int64
	var body atomic.Value
	var calls atomic.Int64
	status.Store(200)
	body.Store(`{"kind":"key","slug":"acme","max_tunnels":25}`)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		w.WriteHeader(int(status.Load()))
		_, _ = w.Write([]byte(body.Load().(string)))
	}))
	defer srv.Close()
	s := NewHTTPStore(srv.URL, "")
	resolve := func() (Grant, error) { return s.Resolve(t.Context(), "T", "") }
	recheck := func() (Grant, error) { return s.Recheck(t.Context(), "T", "acme") }

	if _, err := resolve(); err != nil {
		t.Fatal(err)
	}

	// An outage is reported, and doesn't disturb the cached answer.
	status.Store(500)
	if _, err := recheck(); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("Recheck during an outage = %v", err)
	}
	if got, err := resolve(); err != nil || got.MaxTunnels != 25 {
		t.Fatalf("Resolve from cache during an outage = %+v, %v", got, err)
	}

	// An upgrade is seen at once, by new connections too.
	status.Store(200)
	body.Store(`{"kind":"key","slug":"acme","max_tunnels":1000}`)
	if got, err := recheck(); err != nil || got.MaxTunnels != 1000 {
		t.Fatalf("Recheck after an upgrade = %+v, %v", got, err)
	}
	before := calls.Load()
	if got, err := resolve(); err != nil || got.MaxTunnels != 1000 || calls.Load() != before {
		t.Fatalf("Resolve after an upgrade = %+v, %v with %d calls", got, err, calls.Load()-before)
	}

	// So is a revoke.
	body.Store(`{"slug":""}`)
	if _, err := recheck(); !errors.Is(err, ErrRejected) {
		t.Fatalf("Recheck after a revoke = %v", err)
	}
	if _, err := resolve(); !errors.Is(err, ErrRejected) {
		t.Fatalf("Resolve right after a revoke = %v, want the cached grant gone", err)
	}
}
