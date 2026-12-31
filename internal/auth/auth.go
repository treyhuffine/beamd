// Package auth resolves bearer tokens to developer slugs (PRD §5).
//
// MVP: `file:<path>` pointing at a JSON `{token: slug}` map. Hosted
// deployments can plug in their own Store implementation behind the
// same interface.
package auth

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
)

// ErrRejected is a definite no: the token is unknown or revoked, or it can't
// act in the requested scope.
var ErrRejected = errors.New("credential rejected")

// Refusal is an ErrRejected with a reason that people should read, such as that
// their free data ran out.
type Refusal struct{ Reason string }

func (r *Refusal) Error() string { return "credential refused: " + r.Reason }
func (r *Refusal) Unwrap() error { return ErrRejected }

// ErrUnavailable means the check gave no definite answer, so nothing is known
// about the credential. A new connection is still refused, but a live session
// must be left alone.
var ErrUnavailable = errors.New("credential check unavailable")

// Grant is what an accepted credential may do.
type Grant struct {
	// Slug is the scope tunnels register under.
	Slug string
	// WorkspaceID stays the same across renames and retained slug aliases.
	// Older control planes and self-hosted file stores leave it empty.
	WorkspaceID string
	// MaxTunnels is how many tunnels the scope may have open at once, or 0 when
	// the store sets no limit. The configured limit applies, with a safe 25
	// fallback for HTTP token stores and unlimited by default for file stores.
	MaxTunnels int
	// Notice is a sentence for the people who hold the scope's tunnels, or "".
	Notice string
}

type Store interface {
	// Resolve authorizes a (token, requestedScope). requestedScope is "" when
	// the client didn't ask for a specific scope — use the credential's
	// default. Errors wrap ErrRejected or ErrUnavailable.
	Resolve(ctx context.Context, token, requestedScope string) (Grant, error)
}

// Rechecker is a Store whose answer can change while a session is live. Recheck
// asks the source again, skipping any cache, whether token may still act in
// slug.
type Rechecker interface {
	Recheck(ctx context.Context, token, slug string) (Grant, error)
}

type MemoryStore struct {
	tokens map[string]string
}

func NewMemoryStore(tokens map[string]string) *MemoryStore {
	cp := make(map[string]string, len(tokens))
	for k, v := range tokens {
		cp[k] = v
	}
	return &MemoryStore{tokens: cp}
}

func (s *MemoryStore) Resolve(_ context.Context, token, requestedScope string) (Grant, error) {
	slug, ok := s.tokens[token]
	if !ok {
		return Grant{}, ErrRejected
	}
	// A single-scope credential (OSS token / API key): honor an empty request
	// and an exact match; reject a request for a different scope so a tunnel is
	// never misrouted to a namespace the token can't use.
	if requestedScope != "" && requestedScope != slug {
		return Grant{}, ErrRejected
	}
	return Grant{Slug: slug}, nil
}

// FileStore loads {token: slug} JSON once at construction. Reload on
// SIGHUP / inotify is deliberately deferred — the MVP shape is
// admin-edits-file then restart.
type FileStore struct {
	*MemoryStore
}

func NewFileStore(path string) (*FileStore, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read token store %q: %w", path, err)
	}
	var m map[string]string
	if err := json.Unmarshal(b, &m); err != nil {
		return nil, fmt.Errorf("parse token store %q: %w", path, err)
	}
	return &FileStore{MemoryStore: NewMemoryStore(m)}, nil
}

// Open parses a `token_store:` spec and returns a Store.
// Supported forms:
//   - "file:<path>"     — JSON map on disk (OSS default)
//   - "memory:"         — empty in-memory store (mostly for tests)
//   - "http(s)://..."   — call out to a remote verify endpoint (hosted).
//     The shared secret must be set in the
//     `BEAMD_AUTH_VERIFY_SECRET` env var.
func Open(spec string) (Store, error) {
	switch {
	case strings.HasPrefix(spec, "file:"):
		return NewFileStore(strings.TrimPrefix(spec, "file:"))
	case spec == "memory:":
		return NewMemoryStore(nil), nil
	case strings.HasPrefix(spec, "http://"), strings.HasPrefix(spec, "https://"):
		secret := os.Getenv("BEAMD_AUTH_VERIFY_SECRET")
		if secret == "" {
			return nil, fmt.Errorf("http token_store requires BEAMD_AUTH_VERIFY_SECRET env var")
		}
		return NewHTTPStore(spec, secret), nil
	default:
		return nil, fmt.Errorf("unsupported token_store spec %q", spec)
	}
}
