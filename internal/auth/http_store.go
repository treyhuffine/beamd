package auth

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"sync"
	"time"
)

const (
	defaultHTTPStoreTTL     = 60 * time.Second
	defaultHTTPStoreNegTTL  = 5 * time.Second
	defaultHTTPStoreTimeout = 5 * time.Second

	// httpStoreCacheMax caps the verify cache. Entries are keyed by the
	// (attacker-supplied, pre-auth) token, so without a cap a peer spraying
	// random tokens grows the map until the edge OOMs. Legitimate deployments
	// hold a handful of live tokens; 4096 is three orders of magnitude of
	// headroom.
	httpStoreCacheMax = 4096
)

// HTTPStore validates bearer tokens by POSTing to a remote verify
// endpoint. Used by the hosted beamd so token lifecycle (creation,
// revocation, billing-gating) lives in the web app while beamd
// stays a stateless validator.
//
// Wire contract for the remote endpoint:
//
//	POST <url>
//	Authorization: Bearer <shared secret>   (if non-empty)
//	Content-Type: application/json
//	Body:  {"token": "<the beam bearer token>"}
//
//	200 OK  {"kind":"key","slug":"turing","max_tunnels":25}       → API key: one scope
//	200 OK  {"slug":"turing"}                                     → same (bare; no kind)
//	200 OK  {"kind":"session","scopes":[
//	           {"slug":"trey","max_tunnels":1000},…]}             → user session: a scope SET
//	200 OK  {"slug":""} / {"scopes":[]}                           → definite reject
//	           either with "refused":[{"slug":"trey","reason":…}] → what to tell them
//	anything else                                                 → no answer
//
// max_tunnels, workspace_id and notice are optional. They specify the tunnel
// limit, the workspace shared by all aliases, and a sentence for whoever holds
// the tunnels, for both keys and session scopes.
//
// For a session the requested scope is authorized against the set; an empty
// request resolves to the first scope (the default/personal one).
//
// "No answer" covers network errors, every status but 200, and a 200 that isn't
// one of the shapes above. New connections are refused on it, but live sessions
// are not cut: a 401 means the shared secret is wrong and a 404 that the URL
// is, neither of which says anything about the token.
//
// The verify *result* (single slug, or the scope set) is cached per token
// (~60s positive / ~5s negative); the requested scope is authorized locally on
// each call, so switching scope under one session needs no extra round trip.
type HTTPStore struct {
	url    string
	secret string
	http   *http.Client

	ttl    time.Duration
	negTTL time.Duration

	mu    sync.Mutex
	cache map[string]httpStoreCacheEntry
}

// httpStoreResult is the verify outcome for one token: what it may do, or why
// it may do nothing.
type httpStoreResult struct {
	grants  []Grant              // an API key has one; a session has its scopes, default first
	refused []verifyTokenRefusal // a session's other scopes, when there's a reason to give
	key     bool                 // an API key, which belongs to one workspace
	err     error                // wraps ErrRejected or ErrUnavailable
}

// grantFor picks the grant for a scope, or the default one for "".
func (r httpStoreResult) grantFor(scope string) (Grant, error) {
	if r.err != nil {
		return Grant{}, r.err
	}
	for _, g := range r.grants {
		if scope == "" || g.Slug == scope {
			return g, nil
		}
	}
	for _, f := range r.refused {
		if scope == "" || f.Slug == scope {
			return Grant{}, &Refusal{Reason: f.Reason}
		}
	}
	return Grant{}, ErrRejected
}

type httpStoreCacheEntry struct {
	result  httpStoreResult
	expires time.Time
}

func NewHTTPStore(url, secret string) *HTTPStore {
	return &HTTPStore{
		url:    url,
		secret: secret,
		http:   &http.Client{Timeout: defaultHTTPStoreTimeout},
		ttl:    defaultHTTPStoreTTL,
		negTTL: defaultHTTPStoreNegTTL,
		cache:  make(map[string]httpStoreCacheEntry),
	}
}

// SetTTLs lets callers override the cache durations. Tests use this to
// avoid sleeping; production usually accepts the defaults.
func (s *HTTPStore) SetTTLs(positive, negative time.Duration) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.ttl = positive
	s.negTTL = negative
}

func (s *HTTPStore) Resolve(ctx context.Context, token, requestedScope string) (Grant, error) {
	s.mu.Lock()
	e, ok := s.cache[token]
	s.mu.Unlock()
	if ok && time.Now().Before(e.expires) {
		return e.result.grantFor(requestedScope)
	}
	res, cacheable := s.fetch(ctx, token)
	if res.err != nil && errors.Is(res.err, ErrUnavailable) {
		slog.Warn("auth: HTTPStore verify failed", "err", res.err.Error())
	}
	if cacheable {
		s.store(token, res)
	}
	return res.grantFor(requestedScope)
}

// Recheck implements Rechecker. A definite answer replaces the cached one, so a
// client that reconnects right after being cut is not let back in by it. No
// answer leaves the cache alone.
//
// A key that now names another slug is still good: its workspace was renamed.
func (s *HTTPStore) Recheck(ctx context.Context, token, slug string) (Grant, error) {
	res, _ := s.fetch(ctx, token)
	if !errors.Is(res.err, ErrUnavailable) {
		s.store(token, res)
	}
	if res.key {
		return res.grants[0], nil
	}
	return res.grantFor(slug)
}

func (s *HTTPStore) store(token string, res httpStoreResult) {
	s.mu.Lock()
	defer s.mu.Unlock()
	ttl := s.ttl
	if len(res.grants) == 0 {
		ttl = s.negTTL
	}
	if len(s.cache) >= httpStoreCacheMax {
		s.evictLocked()
	}
	s.cache[token] = httpStoreCacheEntry{result: res, expires: time.Now().Add(ttl)}
}

// evictLocked frees room in a full cache: first drop expired entries (the
// common case — negative entries from token-spraying expire in seconds), then,
// if everything is somehow live, drop arbitrary entries down to half capacity.
// A dropped live entry only costs one re-verify round trip. Caller holds s.mu.
func (s *HTTPStore) evictLocked() {
	now := time.Now()
	for tok, e := range s.cache {
		if now.After(e.expires) {
			delete(s.cache, tok)
		}
	}
	for tok := range s.cache {
		if len(s.cache) <= httpStoreCacheMax/2 {
			break
		}
		delete(s.cache, tok)
	}
}

// verifyTokenResponse is the web app's /api/internal/verify-token body. Its
// field set is guarded against the shared OpenAPI spec by a conformance test
// (see conformance_test.go); `user` and `role` are modelled for completeness.
// Slug and Scopes are pointers because only an explicitly empty one rejects.
type verifyTokenResponse struct {
	Kind        string              `json:"kind"`
	Slug        *string             `json:"slug"`
	WorkspaceID string              `json:"workspace_id,omitempty"`
	MaxTunnels  int                 `json:"max_tunnels,omitempty"`
	Notice      string              `json:"notice,omitempty"`
	User        string              `json:"user,omitempty"`
	Scopes      *[]verifyTokenScope `json:"scopes"`
	// Refused are the scopes left out of Scopes, or the one of a rejected key,
	// that it gives a reason for.
	Refused []verifyTokenRefusal `json:"refused,omitempty"`
}

type verifyTokenScope struct {
	Slug        string `json:"slug"`
	Role        string `json:"role"`
	WorkspaceID string `json:"workspace_id,omitempty"`
	MaxTunnels  int    `json:"max_tunnels,omitempty"`
	Notice      string `json:"notice,omitempty"`
}

type verifyTokenRefusal struct {
	Slug   string `json:"slug"`
	Reason string `json:"reason"`
}

// fetch asks the endpoint about a token. cacheable is false when the endpoint
// couldn't be reached or failed, so the next call tries again.
func (s *HTTPStore) fetch(ctx context.Context, token string) (res httpStoreResult, cacheable bool) {
	unavailable := func(format string, args ...any) httpStoreResult {
		return httpStoreResult{err: fmt.Errorf("%w: "+format, append([]any{ErrUnavailable}, args...)...)}
	}
	body, _ := json.Marshal(struct {
		Token string `json:"token"`
	}{Token: token})

	ctx, cancel := context.WithTimeout(ctx, defaultHTTPStoreTimeout)
	defer cancel()

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, s.url, bytes.NewReader(body))
	if err != nil {
		return unavailable("%w", err), false
	}
	req.Header.Set("Content-Type", "application/json")
	if s.secret != "" {
		req.Header.Set("Authorization", "Bearer "+s.secret)
	}

	resp, err := s.http.Do(req)
	if err != nil {
		return unavailable("%w", err), false
	}
	defer resp.Body.Close()

	switch resp.StatusCode {
	case http.StatusOK:
	case http.StatusUnauthorized:
		// 401 is about *beamd's* `Authorization: Bearer <shared secret>`, not the
		// developer's token.
		return unavailable("verify endpoint returned 401: check BEAMD_AUTH_VERIFY_SECRET matches the web app"), true
	case http.StatusNotFound:
		return unavailable("verify endpoint returned 404: check the token_store URL"), true
	default:
		return unavailable("verify endpoint returned %s", resp.Status), false
	}

	var out verifyTokenResponse
	decoder := json.NewDecoder(resp.Body)
	if err := decoder.Decode(&out); err != nil {
		return unavailable("decode: %w", err), false
	}
	if decoder.Decode(&struct{}{}) != io.EOF {
		return unavailable("unexpected data after verification response"), false
	}

	// A broken scope list cannot tell us that a live client's scope is gone.
	// Keep accepting the original untagged slug and scope responses.
	switch out.Kind {
	case "session":
		if out.Scopes == nil {
			return unavailable("session missing scopes"), false
		}
	case "key":
		if out.Slug == nil || out.Scopes != nil {
			return unavailable("invalid key response"), false
		}
	case "":
	default:
		return unavailable("unknown credential kind"), false
	}
	if out.Scopes != nil {
		if out.Slug != nil && *out.Slug != "" {
			return unavailable("conflicting slug and scopes"), false
		}
		for _, scope := range *out.Scopes {
			if scope.Slug == "" {
				return unavailable("scope missing slug"), false
			}
			res.grants = append(res.grants, newGrant(scope.Slug, scope.WorkspaceID, scope.MaxTunnels, scope.Notice))
		}
		res.refused = out.Refused
		return res, true
	}

	// Otherwise a single-scope credential (key / bare {slug}).
	switch {
	case out.Slug == nil:
		return unavailable("verify endpoint returned neither a slug nor scopes"), false
	case *out.Slug == "" && len(out.Refused) > 0:
		// The key's only workspace, whatever name the client knows it by.
		return httpStoreResult{err: &Refusal{Reason: out.Refused[0].Reason}}, true
	case *out.Slug == "":
		return httpStoreResult{err: ErrRejected}, true
	default:
		return httpStoreResult{grants: []Grant{newGrant(*out.Slug, out.WorkspaceID, out.MaxTunnels, out.Notice)}, key: true}, true
	}
}

// newGrant treats a limit that isn't positive as absent, per the contract.
func newGrant(slug, workspaceID string, maxTunnels int, notice string) Grant {
	return Grant{Slug: slug, WorkspaceID: workspaceID, MaxTunnels: max(maxTunnels, 0), Notice: notice}
}
