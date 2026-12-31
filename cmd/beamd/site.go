package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/dynamismlabs/beamd/internal/devicecode"
)

// siteTimeout is how long a command waits for the website.
const siteTimeout = 20 * time.Second

// site is the website behind a hosted account. It knows what an edge doesn't:
// the plan, what the month used of it, and the links and visits of every
// computer. The types of its answers are in internal/beamdapi.
type site struct {
	api       string // https://www.beamd.ai/api/v1
	token     string
	workspace string // "" is the login's own, or the key's only one
	http      *http.Client
}

// mustSite finds the website through the edge, the way a login does. It exits
// when there is no account, or none that a website belongs to. what says what
// the command wanted from it.
func (ctx *tunnelContext) mustSite(what string) *site {
	ctx.mustAuth()
	s, err := ctx.site(what)
	if err != nil {
		fmt.Fprintln(os.Stderr, "beamd:", err)
		os.Exit(1)
	}
	return s
}

func (ctx *tunnelContext) site(what string) (*site, error) {
	cfg := ctx.Client
	if cfg == nil || cfg.Server == "" || cfg.Token == "" {
		return nil, errors.New(orMsg(ctx.authErr, "not logged in"))
	}
	c, cancel := context.WithTimeout(context.Background(), siteTimeout)
	defer cancel()
	hc := loginClient(cfg.InsecureSkipVerify)
	disc, err := devicecode.Discover(c, hc, cfg.Server)
	if err != nil {
		return nil, fmt.Errorf("couldn't reach %s: %w", cfg.Server, err)
	}
	if disc == nil {
		return nil, fmt.Errorf("%s runs on its own, without the Beamd website, so it has no %s", strings.TrimSuffix(cfg.Server, ":443"), what)
	}
	u, err := url.Parse(disc.TokenURL)
	if err != nil || u.Host == "" || (u.Scheme != "https" && !cfg.InsecureSkipVerify) {
		return nil, fmt.Errorf("%s names a website that can't be used: %q", cfg.Server, disc.TokenURL)
	}
	return &site{
		api:       u.Scheme + "://" + u.Host + "/api/v1",
		token:     cfg.Token,
		workspace: ctx.Scope,
		http:      hc,
	}, nil
}

func (s *site) get(ctx context.Context, path string, query url.Values, answer any) error {
	return s.call(ctx, http.MethodGet, path, query, nil, answer)
}

func (s *site) post(ctx context.Context, path string, body, answer any) error {
	return s.call(ctx, http.MethodPost, path, nil, body, answer)
}

func (s *site) call(ctx context.Context, method, path string, query url.Values, body, answer any) error {
	ctx, cancel := context.WithTimeout(ctx, siteTimeout)
	defer cancel()
	if query == nil {
		query = url.Values{}
	}
	if s.workspace != "" {
		query.Set("workspace", s.workspace)
	}
	var payload io.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		payload = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, s.api+path+"?"+query.Encode(), payload)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+s.token)
	req.Header.Set("Content-Type", "application/json")
	resp, err := s.http.Do(req)
	if err != nil {
		return fmt.Errorf("couldn't reach the Beamd website: %w", err)
	}
	defer resp.Body.Close()
	switch resp.StatusCode {
	case http.StatusOK:
		if err := json.NewDecoder(resp.Body).Decode(answer); err != nil {
			return fmt.Errorf("couldn't read the website's answer: %w", err)
		}
		return nil
	case http.StatusUnauthorized:
		return fmt.Errorf("this login or API key doesn't work anymore. Log in again with `%s login`", self())
	}
	var problem struct {
		Message string `json:"message"`
	}
	if json.NewDecoder(resp.Body).Decode(&problem) == nil && problem.Message != "" {
		return errors.New(problem.Message)
	}
	return fmt.Errorf("the Beamd website answered %s", resp.Status)
}
