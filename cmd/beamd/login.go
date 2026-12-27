package main

// Logging in, and doing it on the way to something else. `beamd open` on a new
// computer is a whole setup: it prints a link, waits for someone to approve it
// in a browser and then opens the tunnel.
//
// A person watching a terminal gets their browser opened and just waits. A
// coding agent can't wait, because it only sees what a command printed once the
// command has ended. So there the link is printed, the login is kept in
// ~/.beamd/login.json and the next command finishes it.

import (
	"bufio"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"time"

	"golang.org/x/term"

	"github.com/dynamismlabs/beamd/internal/config"
	"github.com/dynamismlabs/beamd/internal/devicecode"
)

// agentWait is how long a command nobody watches waits for the approval after
// it opened a browser on this computer. Coding agents stop a command after two
// minutes, and an MCP tool call after one.
const agentWait = 45 * time.Second

// DefaultHost is the hosted control plane the CLI logs in against — the *control
// plane* (the web app), NOT an edge (see docs/identity-and-accounts.md). A bare
// `beamd login` device-code logs in here; the login then assigns the actual edge
// (paid vs free live on different domains).
//
// It defaults to production in code so the published CLI Just Works with no build
// flag. Point it at a staging / self-hosted control plane at runtime with the
// BEAMD_DEFAULT_HOST env var (like `GH_HOST` for the gh CLI) — same published
// binary, different environment. A `-X main.DefaultHost=…` build override still
// works for special builds. (Self-hosters can also ignore all this and use
// `--server <edge> --token`.)
var DefaultHost = "beamd.ai"

// controlPlaneHost is the effective hosted control plane: the BEAMD_DEFAULT_HOST
// env override if set, else the baked-in default. Lets the same published binary
// target staging/dev without a special build.
func controlPlaneHost() string {
	if h := os.Getenv("BEAMD_DEFAULT_HOST"); h != "" {
		return h
	}
	return DefaultHost
}

// isInteractive reports whether a person is typing: stdin is a terminal, not a
// pipe or /dev/null.
func isInteractive() bool { return term.IsTerminal(int(os.Stdin.Fd())) }

// isWatched reports whether a person sees what we print while we print it.
func isWatched() bool { return isInteractive() && term.IsTerminal(int(os.Stderr.Fd())) }

// self is how to run this CLI again. Someone who started it with npx has no
// `beamd` command.
func self() string {
	if os.Getenv("npm_command") == "exec" {
		return "npx @beamd/cli"
	}
	return "beamd"
}

func loginCmd(args []string) {
	fs := flag.NewFlagSet("login", flag.ExitOnError)
	server := fs.String("server", "", "beamd edge address (default: the hosted service; required for self-host)")
	token := fs.String("token", "", "bearer token / API key (copy-paste); omit for device-code login")
	scope := fs.String("scope", "", "default scope for this account (hosted; default: personal)")
	code := addCodeFlag(fs)
	insecure := fs.Bool("insecure", false, "skip TLS verification for the discovery + device-code calls (dev/self-signed setups)")
	configPath := fs.String("config", "", "write to an explicit config path instead of an account (automation)")
	_ = fs.Parse(hoistFlags(args, map[string]bool{"server": true, "token": true, "scope": true, "config": true, "code": true}))

	// Hosted default: a bare `beamd login` (no server, no token) targets the
	// control plane (production by default, or BEAMD_DEFAULT_HOST) and does
	// browser/device-code login. (A pasted --token comes with its own edge, so it
	// always needs --server.)
	if *server == "" && *token == "" {
		*server = controlPlaneHost()
	}
	if *server == "" && isInteractive() {
		r := bufio.NewReader(os.Stdin)
		fmt.Println("Connect this machine to a beamd edge.")
		*server = prompt(r, "edge address (e.g. tunnel.example.com)", "")
	}
	*server = normalizeServerAddr(*server)
	if *server == "" {
		fmt.Fprintln(os.Stderr, "login: --server is required for a self-hosted edge")
		os.Exit(2)
	}

	acct := &config.Account{Server: *server, Token: *token, Kind: "token", InsecureSkipVerify: *insecure}
	if *token == "" {
		acct = mustApprove(*server, "log in", *code, *insecure)
	}

	// Explicit --config writes a standalone {server, token} config (the
	// automation path), bypassing the account store entirely.
	if *configPath != "" {
		cfg := &config.Client{Server: acct.Server, Token: acct.Token, InsecureSkipVerify: *insecure}
		if err := config.SaveClient(cfg, *configPath); err != nil {
			fmt.Fprintln(os.Stderr, "save config:", err)
			os.Exit(1)
		}
		fmt.Println("logged in")
		return
	}

	if *scope != "" {
		acct.DefaultScope = *scope
	}
	current, err := addAccount(acct)
	if err != nil {
		fmt.Fprintln(os.Stderr, "login:", err)
		os.Exit(1)
	}
	fmt.Println(loggedInAs(acct))
	if current != acct.Server {
		fmt.Printf("current account is still %s — pass `--server %s` to target this one\n", current, acct.Server)
	}
}

func loggedInAs(a *config.Account) string {
	if a.DefaultScope != "" {
		return fmt.Sprintf("Logged in as %s (%s)", a.DefaultScope, a.Server)
	}
	return fmt.Sprintf("Logged in (%s)", a.Server)
}

func addCodeFlag(fs *flag.FlagSet) *string {
	return fs.String("code", "", "one-time code from the website that logs this computer in")
}

// mustLogin is mustAuth for the commands that open a tunnel: on a computer that
// isn't logged in yet, it logs in first. purpose completes "to …". code is a
// one-time code that does it without an approval, or "".
func (ctx *tunnelContext) mustLogin(purpose, code string, insecure bool) *config.Client {
	if ctx.Client != nil || ctx.loginServer == "" {
		if code != "" && ctx.Account != nil {
			who := ctx.Account.DefaultScope
			if who == "" {
				who = ctx.Account.Server
			}
			fmt.Fprintf(os.Stderr, "beamd: this computer is already logged in as %s, so the code isn't needed. To switch, run `%s logout` first\n\n", who, self())
		}
		return ctx.mustAuth()
	}
	acct := mustApprove(ctx.loginServer, purpose, code, insecure)
	if _, err := addAccount(acct); err != nil {
		fmt.Fprintln(os.Stderr, "login:", err)
		os.Exit(1)
	}
	fmt.Fprintf(os.Stderr, "%s\n\n", loggedInAs(acct))
	ctx.use(acct)
	return ctx.Client
}

// mustApprove logs this computer in with a one-time code, or gets it approved by
// a person, or exits after printing the link that does it.
func mustApprove(server, purpose, code string, insecure bool) *config.Account {
	if code != "" {
		acct, err := redeem(server, code, insecure)
		if err == nil {
			return acct
		}
		fmt.Fprintf(os.Stderr, "%s\n\n", err)
	}
	acct, prompt, err := approve(server, insecure, purpose)
	switch {
	case err != nil:
		fmt.Fprintln(os.Stderr, "login:", err)
		os.Exit(1)
	case acct == nil:
		fmt.Fprint(os.Stderr, prompt)
		os.Exit(2)
	}
	return acct
}

// redeem logs in with a one-time code from the website. The person who copied it
// was logged in there, so nobody has to approve anything.
func redeem(server, code string, insecure bool) (*config.Account, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	hc := loginClient(insecure)
	disc, err := devicecode.Discover(ctx, hc, server)
	if err != nil {
		return nil, fmt.Errorf("beamd: couldn't check the code: %w", err)
	}
	if disc == nil {
		return nil, fmt.Errorf("beamd: %s doesn't take one-time codes", server)
	}
	p := &devicecode.Pending{Server: server, Insecure: insecure, TokenURL: disc.TokenURL, DeviceCode: code}
	res, err := p.Poll(ctx, hc)
	if err != nil {
		return nil, errors.New("beamd: that code didn't work. Each one works once, for an hour. Approve this computer instead:")
	}
	clearPending()
	return accountFrom(res, p), nil
}

// approve starts a login, or takes up the one that's waiting, and stays for the
// approval as long as this command can. When a later command has to finish it,
// approve returns no account and what to tell the user.
func approve(server string, insecure bool, purpose string) (*config.Account, string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	var res *devicecode.Result
	var err error
	opened := false
	p := loadPending(server)
	if p != nil {
		res, err = p.Poll(ctx, loginClient(p.Insecure))
	} else {
		if p, err = startLogin(ctx, server, insecure); err != nil {
			return nil, "", err
		}
		opened, err = openBrowser(p.URL), devicecode.ErrPending
	}

	if errors.Is(err, devicecode.ErrPending) {
		wait := time.Duration(0)
		if isWatched() {
			wait = time.Until(p.ExpiresAt)
			fmt.Fprint(os.Stderr, watchedPrompt(p, purpose, opened))
		} else if opened {
			wait = agentWait
		}
		waitCtx, stop := context.WithTimeout(context.Background(), wait)
		defer stop()
		res, err = p.Wait(waitCtx, loginClient(p.Insecure))
		if errors.Is(err, context.DeadlineExceeded) {
			return nil, agentPrompt(p), nil
		}
	}
	if err != nil {
		// A command that ran meanwhile may have finished this login.
		if acct := currentAccount(); acct != nil && loadPending(server) == nil && !p.Expired() {
			return acct, "", nil
		}
		clearPending()
		return nil, "", fmt.Errorf("%w. Run the command again for a new link", err)
	}
	clearPending()
	return accountFrom(res, p), "", nil
}

func startLogin(ctx context.Context, server string, insecure bool) (*devicecode.Pending, error) {
	hc := loginClient(insecure)
	disc, err := devicecode.Discover(ctx, hc, server)
	if err != nil {
		return nil, fmt.Errorf("discovery failed: %w\n  → log in with a token instead: %s login --server %s --token <T>\n  → or add --insecure if the server's certificate is self-signed", err, self(), server)
	}
	if disc == nil {
		return nil, fmt.Errorf("this server does not advertise device-code login.\n  → log in with a token instead: %s login --server %s --token <T>\n  → your operator can issue one with `beamd add-developer`", self(), server)
	}
	p, err := devicecode.Start(ctx, hc, disc)
	if err != nil {
		return nil, err
	}
	p.Server, p.Insecure = server, insecure
	// Where it can't be kept (a read-only home), waiting right here still works.
	_ = savePending(p)
	return p, nil
}

func currentAccount() *config.Account {
	g, err := config.LoadGlobal()
	if err != nil || !config.AccountExists(normalizeServerAddr(g.Current)) {
		return nil
	}
	acct, err := config.LoadAccount(normalizeServerAddr(g.Current))
	if err != nil {
		return nil
	}
	return acct
}

// finishPendingLogin adds and returns the account of a login that was approved
// after the command that started it had ended, or nil.
func finishPendingLogin(server string) *config.Account {
	p := loadPending(server)
	if p == nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	res, err := p.Poll(ctx, loginClient(p.Insecure))
	if errors.Is(err, devicecode.ErrPending) || ctx.Err() != nil {
		return nil
	}
	clearPending()
	if err != nil {
		return nil // denied or expired: the next login starts over
	}
	acct := accountFrom(res, p)
	if _, err := addAccount(acct); err != nil {
		fmt.Fprintln(os.Stderr, "login:", err)
		return nil
	}
	fmt.Fprintf(os.Stderr, "%s\n\n", loggedInAs(acct))
	return acct
}

func watchedPrompt(p *devicecode.Pending, purpose string, opened bool) string {
	if !p.URLHasCode {
		return fmt.Sprintf("To %s, open this page and enter the code %s:\n\n  %s\n\nWaiting for you to approve…\n", purpose, p.UserCode, p.URL)
	}
	where := "Open it on any device."
	if opened {
		where = "It should be open in your browser now."
	}
	return fmt.Sprintf("To %s, approve this computer:\n\n  %s\n\n%s Check that it shows %s.\nWaiting for you to approve…\n", purpose, p.URL, where, p.UserCode)
}

func agentPrompt(p *devicecode.Pending) string {
	check := "Check that the page shows " + p.UserCode + "."
	if !p.URLHasCode {
		check = "The page asks for the code " + p.UserCode + "."
	}
	return fmt.Sprintf(`A person has to approve this computer once. Send them this link:

  %s

%s The link works for %d more minutes, on any device.
When they've approved it, run this same command again.
`, p.URL, check, int(time.Until(p.ExpiresAt).Round(time.Minute)/time.Minute))
}

// openBrowser shows url in a browser on this computer, if someone could be
// sitting at it. BROWSER=none turns it off.
func openBrowser(url string) bool {
	if os.Getenv("SSH_CONNECTION") != "" || os.Getenv("CI") != "" || os.Getenv("BROWSER") == "none" {
		return false
	}
	name := "open"
	if runtime.GOOS != "darwin" {
		if os.Getenv("DISPLAY") == "" && os.Getenv("WAYLAND_DISPLAY") == "" {
			return false
		}
		name = "xdg-open"
	}
	cmd := exec.Command(name, url)
	if err := cmd.Start(); err != nil {
		return false
	}
	exited := make(chan error, 1)
	go func() { exited <- cmd.Wait() }()
	select {
	case err := <-exited:
		return err == nil // `open` fails at once without a desktop session
	case <-time.After(2 * time.Second):
		return true // some openers stay for as long as the browser does
	}
}

func loginClient(insecure bool) *http.Client {
	return &http.Client{
		Timeout: 30 * time.Second,
		Transport: &http.Transport{
			Proxy:           http.ProxyFromEnvironment,
			TLSClientConfig: &tls.Config{InsecureSkipVerify: insecure}, //nolint:gosec // opt-in for self-signed dev edges
		},
	}
}

// accountFrom turns an approved login into an account. It's keyed by the edge
// the login assigned, since paid and free live on different domains.
func accountFrom(res *devicecode.Result, p *devicecode.Pending) *config.Account {
	acct := &config.Account{
		Server:             p.Server,
		Token:              res.Token,
		Kind:               "session",
		InsecureSkipVerify: p.Insecure,
	}
	if res.Edge != "" {
		acct.Server = normalizeServerAddr(res.Edge)
	}
	for _, s := range res.Scopes {
		acct.Scopes = append(acct.Scopes, config.ScopeRef{Slug: s.Slug, Role: s.Role})
	}
	if len(acct.Scopes) > 0 {
		acct.DefaultScope = acct.Scopes[0].Slug // personal/first as the standing default
	}
	return acct
}

// addAccount saves the account and returns the server that's current now.
func addAccount(acct *config.Account) (current string, err error) {
	if acct.Transport, err = transportForAccountRefresh(acct.Server); err != nil {
		return "", fmt.Errorf("load existing account: %w", err)
	}
	if err := config.SaveAccount(acct); err != nil {
		return "", fmt.Errorf("save account: %w", err)
	}
	g, err := config.LoadGlobal()
	if err != nil {
		return "", fmt.Errorf("load global config: %w", err)
	}
	// Adopt this account as the current default when there isn't a usable one
	// already — none set, or one left dangling (names an account that no longer
	// exists). A valid current for a *different* account is preserved, so a
	// multi-account user's choice isn't hijacked by a fresh login.
	if g.Current == "" || !config.AccountExists(normalizeServerAddr(g.Current)) {
		g.Current = acct.Server
		if err := config.SaveGlobal(g); err != nil {
			return "", fmt.Errorf("save global config: %w", err)
		}
	}
	return g.Current, nil
}

// transportForAccountRefresh keeps an operator/user's explicit transport pin
// when login refreshes the credential for the same edge. An omitted transport
// remains omitted so the account kind continues to select the product default.
func transportForAccountRefresh(server string) (string, error) {
	if !config.AccountExists(server) {
		return "", nil
	}
	existing, err := config.LoadAccount(server)
	if err != nil {
		return "", err
	}
	return existing.Transport, nil
}

// loadPending returns the login that's waiting for approval on server, or nil.
func loadPending(server string) *devicecode.Pending {
	path, err := config.PendingLoginPath()
	if err != nil {
		return nil
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	var p devicecode.Pending
	if json.Unmarshal(raw, &p) != nil || p.Server != server || p.Expired() {
		return nil
	}
	return &p
}

func savePending(p *devicecode.Pending) error {
	path, err := config.PendingLoginPath()
	if err != nil {
		return err
	}
	raw, err := json.Marshal(p)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	return os.WriteFile(path, raw, 0o600)
}

func clearPending() {
	if path, err := config.PendingLoginPath(); err == nil {
		_ = os.Remove(path)
	}
}
