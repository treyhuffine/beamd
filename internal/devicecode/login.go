// Package devicecode implements the beam client's device-code login
// dance against a hosted web app. RFC 8628-shaped: the CLI requests a
// device + user code, shows a link, polls until someone approves it in a
// browser, then returns the issued bearer token.
//
// The web app is the canonical source of truth for device-code state;
// beam's role here is purely client-side. Server-side endpoints live
// in the operator's Next.js/whatever app, not in this repo.
package devicecode

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"
)

// Discovery is the response body of `/.well-known/beam-auth` on the
// beamd edge. Empty fields → device-code login is not offered (OSS).
type Discovery struct {
	DeviceCodeURL   string `json:"device_code_url,omitempty"`
	TokenURL        string `json:"token_url,omitempty"`
	VerificationURI string `json:"verification_uri,omitempty"`
}

// DeviceCodeResponse is what the web app's device-code endpoint returns.
// Shape mirrors RFC 8628 §3.2.
type DeviceCodeResponse struct {
	DeviceCode      string `json:"device_code"`
	UserCode        string `json:"user_code"`
	VerificationURI string `json:"verification_uri,omitempty"`
	// VerificationURIComplete is VerificationURI with the user code filled in.
	VerificationURIComplete string `json:"verification_uri_complete,omitempty"`
	ExpiresIn               int    `json:"expires_in"`
	Interval                int    `json:"interval,omitempty"`
}

// Scope is one org the issued session may act in (slug + role).
type Scope struct {
	Slug string `json:"slug"`
	Role string `json:"role,omitempty"`
}

// TokenResponse is what the web app's token-poll endpoint returns.
// One of AccessToken (success) or Error (pending / denied / expired).
// Error codes mirror RFC 8628 §3.5.
//
// On success, hosted deployments also return the **edge** this account
// tunnels through (per tier — paid vs free live on different domains) and the
// user's **scopes**. Both are optional: when omitted, the account falls back to
// the login host and an empty scope set (single-edge / self-host case).
type TokenResponse struct {
	AccessToken string  `json:"access_token,omitempty"`
	Edge        string  `json:"edge,omitempty"`
	Scopes      []Scope `json:"scopes,omitempty"`
	Error       string  `json:"error,omitempty"`
}

// Result is the outcome of an approved login: the bearer session plus the
// assigned edge + scope set (both may be empty).
type Result struct {
	Token  string
	Edge   string
	Scopes []Scope
}

// Discover fetches `/.well-known/beam-auth` on the beamd server.
// Returns (nil, nil) when the server doesn't advertise device-code
// endpoints (i.e. OSS deployments where the CLI should require --token).
func Discover(ctx context.Context, hc *http.Client, serverAddr string) (*Discovery, error) {
	url := normalizeDiscoveryURL(serverAddr)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	resp, err := hc.Do(req)
	if err != nil {
		return nil, fmt.Errorf("GET %s: %w", url, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("GET %s returned %s", url, resp.Status)
	}
	var d Discovery
	if err := json.NewDecoder(resp.Body).Decode(&d); err != nil {
		return nil, fmt.Errorf("decode discovery: %w", err)
	}
	if d.DeviceCodeURL == "" || d.TokenURL == "" {
		return nil, nil
	}
	return &d, nil
}

// ErrPending means nobody has approved the login yet.
var ErrPending = errors.New("waiting for approval")

// Pending is a login that waits for someone to approve it in a browser. The CLI
// keeps it on disk, so a later command can finish what this one started: a
// coding agent's command ends long before a person gets to the link.
type Pending struct {
	Server     string    `json:"server"` // where the login was started
	Insecure   bool      `json:"insecure,omitempty"`
	TokenURL   string    `json:"token_url"`
	DeviceCode string    `json:"device_code"`
	UserCode   string    `json:"user_code"`
	URL        string    `json:"url"`                    // the page to approve it on
	URLHasCode bool      `json:"url_has_code,omitempty"` // whether URL fills in the code
	Interval   int       `json:"interval"`               // seconds between polls
	ExpiresAt  time.Time `json:"expires_at"`
}

// Expired reports whether the link stopped working.
func (p *Pending) Expired() bool { return !time.Now().Before(p.ExpiresAt) }

// Start asks the web app for a new login.
func Start(ctx context.Context, hc *http.Client, disc *Discovery) (*Pending, error) {
	dc, err := requestDeviceCode(ctx, hc, disc.DeviceCodeURL)
	if err != nil {
		return nil, err
	}
	p := &Pending{
		TokenURL:   disc.TokenURL,
		DeviceCode: dc.DeviceCode,
		UserCode:   dc.UserCode,
		URL:        disc.VerificationURI,
		Interval:   dc.Interval,
		ExpiresAt:  time.Now().Add(time.Duration(dc.ExpiresIn) * time.Second),
	}
	if dc.VerificationURI != "" {
		p.URL = dc.VerificationURI
	}
	if dc.VerificationURIComplete != "" {
		p.URL, p.URLHasCode = dc.VerificationURIComplete, true
	}
	if p.URL == "" {
		return nil, errors.New("server did not return a verification URI")
	}
	if p.Interval <= 0 {
		p.Interval = 5
	}
	if dc.ExpiresIn <= 0 {
		p.ExpiresAt = time.Now().Add(10 * time.Minute)
	}
	return p, nil
}

// Poll asks once whether the login was approved. It returns ErrPending while
// nobody has answered, and any other error only when this login can't succeed
// anymore, or when ctx ended.
func (p *Pending) Poll(ctx context.Context, hc *http.Client) (*Result, error) {
	tok, err := pollToken(ctx, hc, p.TokenURL, p.DeviceCode)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, fmt.Errorf("%w (%w)", ErrPending, err) // a network blip, ask again later
	}
	if tok.AccessToken != "" {
		return &Result{Token: tok.AccessToken, Edge: tok.Edge, Scopes: tok.Scopes}, nil
	}
	switch tok.Error {
	case "slow_down":
		p.Interval += 5
		return nil, ErrPending
	case "access_denied":
		return nil, errors.New("the login was denied")
	case "expired_token":
		return nil, errors.New("the link expired before anyone approved it")
	case "invalid_grant", "invalid_request", "invalid_client", "unsupported_grant_type":
		// Hard OAuth errors: the code is unusable (already redeemed, malformed),
		// so asking again can never succeed.
		return nil, fmt.Errorf("server returned %s", tok.Error)
	default: // "authorization_pending", and anything newer than this CLI
		return nil, ErrPending
	}
}

// Wait polls until the login is approved, fails or expires, or ctx ends.
func (p *Pending) Wait(ctx context.Context, hc *http.Client) (*Result, error) {
	for !p.Expired() {
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(time.Duration(p.Interval) * time.Second):
		}
		res, err := p.Poll(ctx, hc)
		if !errors.Is(err, ErrPending) {
			return res, err
		}
	}
	return nil, errors.New("the link expired before anyone approved it")
}

func requestDeviceCode(ctx context.Context, hc *http.Client, url string) (*DeviceCodeResponse, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, strings.NewReader("{}"))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := hc.Do(req)
	if err != nil {
		return nil, fmt.Errorf("POST %s: %w", url, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("POST %s returned %s", url, resp.Status)
	}
	var dc DeviceCodeResponse
	if err := json.NewDecoder(resp.Body).Decode(&dc); err != nil {
		return nil, fmt.Errorf("decode device-code response: %w", err)
	}
	if dc.DeviceCode == "" || dc.UserCode == "" {
		return nil, fmt.Errorf("device-code response missing required fields")
	}
	return &dc, nil
}

func pollToken(ctx context.Context, hc *http.Client, url, deviceCode string) (*TokenResponse, error) {
	body, _ := json.Marshal(map[string]string{"device_code": deviceCode})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := hc.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	var tok TokenResponse
	if err := json.NewDecoder(resp.Body).Decode(&tok); err != nil {
		return nil, fmt.Errorf("decode token response: %w", err)
	}
	return &tok, nil
}

// normalizeDiscoveryURL accepts either `host:port` or a full URL and
// returns the full discovery URL.
func normalizeDiscoveryURL(serverAddr string) string {
	if strings.HasPrefix(serverAddr, "http://") || strings.HasPrefix(serverAddr, "https://") {
		return strings.TrimRight(serverAddr, "/") + "/.well-known/beam-auth"
	}
	if !strings.Contains(serverAddr, ":") {
		serverAddr = serverAddr + ":443"
	}
	return "https://" + serverAddr + "/.well-known/beam-auth"
}
