package edge

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/dynamismlabs/beamd/internal/naming"
)

// scopeHostnames mirrors the control plane's
// GET /api/internal/scope-hostnames response (beamdapi.ScopeHostnamesResponse).
type scopeHostnames struct {
	PrimarySlug string        `json:"primary_slug"`
	Slugs       []string      `json:"slugs"`
	Shape       string        `json:"shape"`
	Domains     []scopeDomain `json:"domains"`
	PrimaryHost string        `json:"primary_host"`
}

type scopeDomain struct {
	Domain   string `json:"domain"`
	Primary  bool   `json:"primary"`
	CertMode string `json:"cert_mode"`
}

// hostnamesClient fetches + caches a scope's hostname set so a tunnel can be
// registered under all of them (retained rename aliases + verified custom
// domains, url-model §4). nil when the edge isn't in hosted mode (no HTTP token
// store) — registration then falls back to the single default host.
type hostnamesClient struct {
	url    string
	secret string
	ttl    time.Duration // short, so a new name or domain counts right away
	client *http.Client

	mu    sync.Mutex
	cache map[string]hostnamesEntry

	announcing chan struct{} // one slot per announcement on its way
	noAnnounce atomic.Bool   // the control plane doesn't take them
}

type hostnamesEntry struct {
	val *scopeHostnames
	at  time.Time
}

// newHostnamesClient derives the scope-hostnames endpoint from the verify-token
// token-store URL (same control plane + same shared secret). Returns nil for a
// non-HTTP store (self-host), where there are no aliases/custom domains.
func newHostnamesClient(tokenStore string) *hostnamesClient {
	if !strings.HasPrefix(tokenStore, "http://") &&
		!strings.HasPrefix(tokenStore, "https://") {
		return nil
	}
	u := strings.Replace(tokenStore, "/verify-token", "/scope-hostnames", 1)
	if u == tokenStore {
		if i := strings.LastIndex(tokenStore, "/"); i >= 0 {
			u = tokenStore[:i] + "/scope-hostnames"
		}
	}
	return hostnamesClientAt(u, os.Getenv("BEAMD_AUTH_VERIFY_SECRET"))
}

func hostnamesClientAt(url, secret string) *hostnamesClient {
	return &hostnamesClient{
		url:    url,
		secret: secret,
		ttl:    15 * time.Second,
		client: &http.Client{Timeout: 5 * time.Second},
		cache:  make(map[string]hostnamesEntry),

		announcing: make(chan struct{}, 16),
	}
}

// announce tells the control plane that a link opened, so a new user's browser
// can show it the moment it's live instead of at its first visit. It never holds
// up the link: it runs on its own, and is skipped when too many are on their way,
// as after a restart when every link returns at once.
func (c *hostnamesClient) announce(slug, name, host string) {
	if c == nil || c.noAnnounce.Load() {
		return
	}
	select {
	case c.announcing <- struct{}{}:
	default:
		return
	}
	go func() {
		defer func() { <-c.announcing }()
		body, err := json.Marshal(map[string]string{"slug": slug, "name": name, "host": host})
		if err != nil {
			return
		}
		url := strings.TrimSuffix(c.url, "/scope-hostnames") + "/tunnel-opened"
		req, err := http.NewRequest(http.MethodPost, url, bytes.NewReader(body))
		if err != nil {
			return
		}
		req.Header.Set("Content-Type", "application/json")
		if c.secret != "" {
			req.Header.Set("Authorization", "Bearer "+c.secret)
		}
		resp, err := c.client.Do(req)
		if err != nil {
			slog.Debug("could not announce an open link", "err", err.Error())
			return
		}
		_ = resp.Body.Close()
		if resp.StatusCode == http.StatusNotFound || resp.StatusCode == http.StatusMethodNotAllowed {
			c.noAnnounce.Store(true)
		}
	}()
}

// get returns the scope's hostnames, cached long enough for an agent that brings
// many links back at once. When the control plane doesn't answer it returns the
// last ones it knew, or nil — the caller then falls back to the single default
// host (fail-soft).
func (c *hostnamesClient) get(slug string) *scopeHostnames {
	c.mu.Lock()
	known := c.cache[slug]
	c.mu.Unlock()
	if known.val != nil && time.Since(known.at) < c.ttl {
		return known.val
	}

	val := c.fetch(slug)
	if val == nil {
		return known.val
	}
	c.mu.Lock()
	c.cache[slug] = hostnamesEntry{val: val, at: time.Now()}
	c.mu.Unlock()
	return val
}

func (c *hostnamesClient) fetch(slug string) *scopeHostnames {
	req, err := http.NewRequest(http.MethodGet, c.url+"?slug="+url.QueryEscape(slug), nil)
	if err != nil {
		return nil
	}
	if c.secret != "" {
		req.Header.Set("Authorization", "Bearer "+c.secret)
	}
	resp, err := c.client.Do(req)
	if err != nil {
		return nil
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil
	}
	var sh scopeHostnames
	if err := json.NewDecoder(resp.Body).Decode(&sh); err != nil {
		return nil
	}
	return &sh
}

// hostsForTunnel returns every hostname a tunnel `name` (in scope `slug`) should
// answer on, and the primary host to render back to the client. In hosted mode
// it includes the default-shape host for every bound slug (primary + retained
// aliases) plus `<name>.<domain>` for each verified custom domain; the primary is
// the custom primary domain if one exists, else the default-shape primary-slug
// host. Without a hostnames client (self-host) or on fetch failure it's just the
// single default host.
func (e *Edge) hostsForTunnel(name, slug string) (hosts []string, primary string) {
	base := e.cfg.BaseDomain
	shape := e.cfg.Shape()
	defaultHost := naming.Hostname(name, slug, base, shape)

	if e.hostnames == nil {
		return []string{defaultHost}, defaultHost
	}
	sh := e.hostnames.get(slug)
	if sh == nil {
		return []string{defaultHost}, defaultHost
	}

	seen := make(map[string]bool)
	add := func(h string) {
		if h != "" && !seen[h] {
			seen[h] = true
			hosts = append(hosts, h)
		}
	}

	// Default-shape host for every bound slug (primary + retained aliases).
	for _, s := range sh.Slugs {
		add(naming.Hostname(name, s, base, shape))
	}
	if len(hosts) == 0 {
		add(defaultHost)
	}

	// Custom-domain hosts (wildcard: `<name>.<domain>`).
	var primaryDomain string
	for _, d := range sh.Domains {
		add(name + "." + d.Domain)
		if d.Primary {
			primaryDomain = d.Domain
		}
	}

	if primaryDomain != "" {
		primary = name + "." + primaryDomain
	} else {
		ps := sh.PrimarySlug
		if ps == "" {
			ps = slug
		}
		primary = naming.Hostname(name, ps, base, shape)
	}
	if primary == "" {
		primary = defaultHost
	}
	return hosts, primary
}
