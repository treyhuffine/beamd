package main

// Client-side subcommands of the single `beamd` binary: login, up, down,
// list, and the internal `agent` background worker. The edge/server
// subcommands (serve, init, add-developer, provision-dev) live in
// main.go; both roles ship in one binary.

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"log/slog"
	"net"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"golang.org/x/term"

	"github.com/dynamismlabs/beamd/internal/client"
	"github.com/dynamismlabs/beamd/internal/config"
	"github.com/dynamismlabs/beamd/internal/daemon"
	"github.com/dynamismlabs/beamd/internal/naming"
	"github.com/dynamismlabs/beamd/internal/service"
)

func defaultConfigPath() string {
	p, err := config.DefaultClientPath()
	if err != nil {
		return "" // caller will get a clearer error from LoadClient
	}
	return p
}

// normalizeServerAddr tolerates a pasted scheme/trailing slash and adds the
// default :443 when no port is given, so users can type just the host.
func normalizeServerAddr(addr string) string {
	addr = strings.TrimSpace(addr)
	if addr == "" {
		return ""
	}
	addr = strings.TrimPrefix(addr, "https://")
	addr = strings.TrimPrefix(addr, "http://")
	addr = strings.TrimSuffix(addr, "/")
	if _, _, err := net.SplitHostPort(addr); err != nil {
		addr = net.JoinHostPort(addr, "443") // no port → default to 443
	}
	return addr
}

// hoistFlags reorders args so flag tokens come before positional args.
// Go's flag package stops parsing at the first non-flag arg, so without
// this `beamd up 3001 --as hello` (the documented form) would treat
// `--as hello` as positionals. valueFlags names the flags that consume a
// following value token (so we move the value along with the flag).
func hoistFlags(args []string, valueFlags map[string]bool) []string {
	var flags, positional []string
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a != "-" && strings.HasPrefix(a, "-") {
			flags = append(flags, a)
			name := strings.TrimLeft(a, "-")
			if !strings.Contains(a, "=") && valueFlags[name] && i+1 < len(args) {
				flags = append(flags, args[i+1])
				i++
			}
			continue
		}
		positional = append(positional, a)
	}
	return append(flags, positional...)
}

// openResult is the JSON shape emitted by `beamd open --json` (both modes).
type openResult struct {
	URL        string `json:"url"`
	Name       string `json:"name"`
	Port       int    `json:"port"`
	Slug       string `json:"slug"`
	BaseDomain string `json:"baseDomain"`

	Update *updateInfo `json:"update,omitempty"` // set when a newer beamd is out
}

func openCmd(args []string) {
	fs := flag.NewFlagSet("open", flag.ExitOnError)
	asFlag := fs.String("as", "", "literal subdomain label (defaults to the project's folder)")
	fromFlag := fs.String("from", "", "derive the label from: port | dir | repo | branch | worktree")
	detach := fs.Bool("detach", false, "keep the link open in the background until `beamd close`, also after a restart, and return immediately")
	fs.BoolVar(detach, "d", false, "shorthand for --detach")
	jsonOut := fs.Bool("json", false, "print exactly one JSON object describing the tunnel, and nothing else")
	quiet := fs.Bool("quiet", false, "don't print visits")
	fs.BoolVar(quiet, "q", false, "shorthand for --quiet")
	code := addCodeFlag(fs)
	insecure := fs.Bool("insecure", false, "skip edge TLS verification (self-signed dev edges only)")
	cf := addClientFlags(fs)
	_ = fs.Parse(hoistFlags(args, clientFlagValueNames("as", "from", "code")))

	ctx := resolveContext(cf)

	// Target a port number, a beamd.yaml `services:` name, or — with no arg —
	// the repo's sole service.
	arg, errMsg := chooseOpenArg(fs.NArg(), fs.Arg(0), ctx.Project)
	if errMsg != "" {
		fmt.Fprintln(os.Stderr, errMsg)
		os.Exit(2)
	}

	port, svcLabel, terr := resolveOpenTarget(arg, ctx.Project)
	if terr != nil {
		fmt.Fprintln(os.Stderr, terr)
		os.Exit(2)
	}

	cfg := ctx.mustLogin("open your link", *code, *insecure)
	ins := *insecure || cfg.InsecureSkipVerify

	// A named service contributes its own name as the label unless --as/--from
	// override; then the normal naming ladder runs.
	label, spare, err := resolveLabel(effectiveLabel(*asFlag, *fromFlag, svcLabel), *fromFlag, ctx, port)
	if err != nil {
		fmt.Fprintln(os.Stderr, "name:", err)
		os.Exit(2)
	}

	if *detach {
		openDetached(ctx, port, label, spare, *jsonOut, ins)
		return
	}
	openForeground(ctx, cfg, port, label, spare, *jsonOut, *quiet, ins)
}

// openForeground holds the tunnel in *this* process (the default, like
// ngrok): it opens its own connection to the edge, registers, prints the
// URL, and blocks until interrupted — then tears the tunnel down. No
// agent is involved. `label` is the already-resolved tunnel name, and spare is
// what to use when it's taken.
func openForeground(tc *tunnelContext, cfg *config.Client, port int, label, spare string, jsonOut, quiet, insecure bool) {
	quietClientLogs()

	visits := &daemon.Visits{}
	show := !jsonOut && !quiet && term.IsTerminal(int(os.Stdout.Fd()))
	printed := make(chan struct{}) // closed once the link is on screen, above its visits
	c, label, url, err := dialAndRegister(cfg, port, label, spare, tc.Scope, insecure, func(v client.Visit) {
		visits.Add(v)
		if show {
			<-printed
			fmt.Println(visitLine(v, ""))
		}
	})
	if err != nil {
		fmt.Fprintln(os.Stderr, "open failed:", err)
		os.Exit(1)
	}
	defer c.Close()
	// Only from here on: until there is a tunnel to close, Ctrl-C ends the
	// process on the spot.
	sigs := stopSignals()
	held := holdTunnel(tc.AgentSocket, c, label, url, port, visits)

	if jsonOut {
		printOpenResult(openResult{URL: url, Name: label, Port: port, Slug: c.Slug(), BaseDomain: c.BaseDomain(), Update: updateTo(c.LatestVersion())})
	} else {
		fmt.Printf("%s  →  http://localhost:%d\n\n%s\n", url, port, "Your link is live. Press Ctrl-C to close it, or add -d to keep it open in the background.")
		if out, err := os.Stdout.Stat(); err == nil && out.Mode()&os.ModeCharDevice == 0 {
			// A script or a coding agent, which often ends the command with its
			// own task and then finds the link gone.
			fmt.Fprintln(os.Stderr, "\nbeamd: this link closes when this command ends. To keep it open, run the same command with -d.")
		}
		mentionUpdate(c.LatestVersion())
		if show {
			fmt.Println()
		}
	}
	close(printed)

	go func() { reportApp(checkApp(port, hostOf(url))) }()

	// Block until stopped. The client keeps the tunnel alive across network
	// blips on its own (reconnect + replay); we only exit on a signal or on
	// `beamd close`.
	message := "shutting down…"
	select {
	case <-sigs:
	case <-held.Closed():
		message = "closed by `beamd close`"
	}
	_ = c.Close()
	held.Release()
	if !jsonOut {
		fmt.Fprintln(os.Stderr, "\n"+message)
	}
}

// stopSignals reports what ends a foreground command: Ctrl-C, a plain `kill`,
// or its terminal closing. Under nohup the terminal closing is ignored, as
// asked. SIGPIPE is ignored so that printing to a terminal that just went away
// can't end the process before the tunnel is closed.
func stopSignals() <-chan os.Signal {
	signal.Ignore(syscall.SIGPIPE)
	sigs := make(chan os.Signal, 1)
	signal.Notify(sigs, syscall.SIGINT, syscall.SIGTERM)
	if !signal.Ignored(syscall.SIGHUP) {
		signal.Notify(sigs, syscall.SIGHUP)
	}
	return sigs
}

// holdTunnel makes this process's tunnel show up in `beamd list`. A place that
// won't allow it (a sandbox, a read-only home) still gets a working tunnel.
func holdTunnel(agentSocket string, c *client.Client, name, url string, port int, visits *daemon.Visits) *daemon.Held {
	held, err := daemon.Hold(agentSocket, func() daemon.ListItem {
		return daemon.ListItem{Name: name, Port: port, URL: url, Healthy: c.IsHealthy(), Slug: c.Slug()}
	}, func() { _ = c.Close() }, visits)
	if err != nil {
		slog.Debug("tunnel won't appear in `beamd list`", "err", err.Error())
		return nil
	}
	return held
}

// openDetached hands the tunnel to the selected profile's background agent
// and returns immediately. This is the path automation (e.g. Flow) uses.
func openDetached(tc *tunnelContext, port int, label, spare string, jsonOut, insecure bool) {
	lc := ensureAgent(tc, insecure)

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if tc.keepsTunnels() {
		if h, err := lc.Ping(ctx); err == nil && h.Version != Version {
			fmt.Fprintln(os.Stderr, "beamd:", olderAgent(h.Version))
		}
	}

	resp, err := lc.OpenNamed(ctx, port, label, spare, tc.Scope)
	if err != nil {
		fmt.Fprintln(os.Stderr, "open failed:", err)
		os.Exit(1)
	}
	if jsonOut {
		printOpenResult(openResult{URL: resp.URL, Name: resp.Name, Port: resp.Port, Slug: resp.Slug, BaseDomain: resp.BaseDomain, Update: updateTo(resp.LatestVersion)})
	} else {
		fmt.Println(resp.URL)
		mentionOtherLinks(ctx, lc, resp)
		mentionUpdate(resp.LatestVersion)
	}
	reportApp(checkApp(port, hostOf(resp.URL)))
}

// mentionOtherLinks says when the port already had a link. It stays open and now
// shows this app, which someone who has that link may not be meant to see.
func mentionOtherLinks(ctx context.Context, lc *daemon.LocalClient, opened *daemon.OpenResponse) {
	items, err := lc.List(ctx)
	if err != nil {
		return
	}
	for _, it := range items {
		if it.Port == opened.Port && it.Name != opened.Name {
			fmt.Fprintf(os.Stderr, "beamd: port %d is also open at %s. To close that one, run `beamd close %s`\n", it.Port, it.URL, it.Name)
		}
	}
}

// printOpenResult writes exactly one JSON object (one line, trailing
// newline) to stdout — nothing else, so callers can pipe into `jq`.
func printOpenResult(r openResult) {
	enc := json.NewEncoder(os.Stdout)
	_ = enc.Encode(r)
}

// quietClientLogs silences the client's INFO chatter (connect/replay)
// so foreground output is just the URL + status; WARN and above (e.g.
// reconnect failures) still surface on stderr.
func quietClientLogs() {
	slog.SetDefault(slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelWarn})))
}

// reportAccessChange tells someone watching a foreground tunnel that the edge
// ended its access, or gave it back. It writes to stderr, so --json output
// stays clean.
func reportAccessChange(problem string) {
	if problem == "" {
		fmt.Fprintln(os.Stderr, "\nbeamd: access restored, the tunnel is coming back")
		return
	}
	fmt.Fprintf(os.Stderr, "\nbeamd: tunnel offline. %s\n", sentence(problem))
	fmt.Fprintln(os.Stderr, "beamd: still trying, up to 5 minutes apart. If you logged in again or changed the key, restart this command.")
}

// sentence makes an edge message read as one: capitalized, with a full stop
// unless it ends in a link the stop would become part of.
func sentence(s string) string {
	if s == "" {
		return s
	}
	s = strings.ToUpper(s[:1]) + s[1:]
	if last := s[strings.LastIndexByte(s, ' ')+1:]; !strings.Contains(last, "://") && !strings.HasSuffix(s, ".") {
		s += "."
	}
	return s
}

// mustYamuxWindow resolves BEAMD_YAMUX_STREAM_WINDOW_BYTES once for this CLI
// process, exiting with a clear message on a present-invalid value (§8.1). Every
// foreground client entry point (open, run, check) funnels through it so they use
// the same resolver as the edge and the detached agent.
func mustYamuxWindow() int64 {
	w, err := config.ResolveYamuxWindow()
	if err != nil {
		fmt.Fprintln(os.Stderr, "config:", err)
		os.Exit(1)
	}
	if err := config.ValidateAgentYamuxWindow(w); err != nil {
		fmt.Fprintln(os.Stderr, "config:", err)
		os.Exit(1)
	}
	return w
}

// mustTransport resolves the process-level BEAMD_TRANSPORT override over the
// selected account/explicit config and exits on an invalid value. The same
// resolver supplies the hosted session versus self-hosted token default for
// foreground, detached-agent, and check paths.
func mustTransport(cfg *config.Client) string {
	mode, err := config.ResolveClientTransport(cfg)
	if err != nil {
		fmt.Fprintln(os.Stderr, "config:", err)
		os.Exit(1)
	}
	return mode
}

// dialAndRegister opens a foreground connection to the edge and registers
// name→port, or spare→port if name is taken. It returns the live client, the
// name it got and its public URL. The caller owns closing the client.
func dialAndRegister(cfg *config.Client, port int, name, spare, scope string, insecure bool, onVisit func(client.Visit)) (*client.Client, string, string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	c, err := client.Connect(ctx, cfg.Server, cfg.Token, client.Options{
		InsecureSkipVerify:     insecure,
		Scope:                  scope,
		YamuxStreamWindowBytes: mustYamuxWindow(),
		Transport:              mustTransport(cfg),
		OnAccessChange:         reportAccessChange,
		OnVisit:                onVisit,
		Version:                Version,
	})
	cancel()
	if err != nil {
		return nil, "", "", fmt.Errorf("connect to edge: %w", err)
	}
	url, err := c.Register(name, port)
	if spare != "" && daemon.IsNameTaken(err) {
		name = spare
		url, err = c.Register(name, port)
	}
	if err != nil {
		_ = c.Close()
		return nil, "", "", err
	}
	return c, name, url, nil
}

// splitRunArgs splits `run` args on the first "--": the part before is
// run's own flags + optional name, the part after is the command to execute.
// ok is false when there's no "--" or nothing follows it.
func splitRunArgs(args []string) (runArgs, cmdArgs []string, ok bool) {
	for i, a := range args {
		if a == "--" {
			if i == len(args)-1 {
				return nil, nil, false
			}
			return args[:i], args[i+1:], true
		}
	}
	return nil, nil, false
}

// runCmd wraps a command as a tunnel: it resolves the edge + name like
// `open` (account, beamd.yaml, --as/--from), connects to the edge *first*
// (fail fast on a bad token before booting the dev server), then runs the
// command with $PORT/$HOST/$BEAMD_URL set and any framework flags injected,
// waits for it to listen, registers, and cleans up (tunnel + the command's
// whole process group) on Ctrl-C or when the command exits. The name is
// optional — it falls through the naming ladder when omitted.
//
// Usage: beamd run [name] [--as L|--from S] [--port N] [--json] -- <cmd...>
func runCmd(args []string) {
	runArgs, cmdArgs, ok := splitRunArgs(args)
	if !ok {
		fmt.Fprintln(os.Stderr, "usage: beamd run [name] [--as label | --from src] [--port N] [--json] -- <command> [args...]")
		os.Exit(2)
	}

	fs := flag.NewFlagSet("run", flag.ExitOnError)
	asFlag := fs.String("as", "", "literal subdomain label")
	fromFlag := fs.String("from", "", "derive the label from: port | dir | repo | branch | worktree")
	portFlag := fs.Int("port", 0, "local port to expose (0 = pick a free one and set $PORT)")
	jsonOut := fs.Bool("json", false, "print one JSON object describing the tunnel, and nothing else")
	code := addCodeFlag(fs)
	insecure := fs.Bool("insecure", false, "skip edge TLS verification (self-signed dev edges only)")
	cf := addClientFlags(fs)
	_ = fs.Parse(hoistFlags(runArgs, clientFlagValueNames("as", "from", "port", "code")))

	if fs.NArg() > 1 {
		fmt.Fprintln(os.Stderr, "usage: beamd run [name] ... -- <command> [args...]")
		os.Exit(2)
	}

	ctx := resolveContext(cf)
	cfg := ctx.mustLogin("open your link", *code, *insecure)

	port := *portFlag
	if port == 0 {
		port = freePort()
	}

	// A positional name is an explicit literal (like --as); otherwise walk
	// the naming ladder (--as/--from → beamd.yaml → global → project).
	var label string
	if fs.NArg() == 1 {
		label = fs.Arg(0)
		if err := naming.ValidateLabel(label); err != nil {
			fmt.Fprintln(os.Stderr, "invalid name:", err)
			os.Exit(2)
		}
	} else {
		l, spare, err := resolveLabel(*asFlag, *fromFlag, ctx, port)
		if err != nil {
			fmt.Fprintln(os.Stderr, "name:", err)
			os.Exit(2)
		}
		// The command gets its URL before it starts, so settle the name now.
		if spare != "" && ctx.nameInUse(l) {
			l = spare
		}
		label = l
	}

	quietClientLogs()

	// Connect BEFORE spawning the child, so a bad token / unreachable edge
	// fails immediately rather than after the dev server boots. Slug + base
	// are known right after Connect, so the child can be handed its public
	// URL up front (BEAMD_URL, allowed-hosts) even though we register later.
	visits := &daemon.Visits{}
	dialCtx, cancelDial := context.WithTimeout(context.Background(), 30*time.Second)
	c, err := client.Connect(dialCtx, cfg.Server, cfg.Token, client.Options{
		InsecureSkipVerify:     *insecure || cfg.InsecureSkipVerify,
		Scope:                  ctx.Scope,
		YamuxStreamWindowBytes: mustYamuxWindow(),
		Transport:              mustTransport(cfg),
		OnAccessChange:         reportAccessChange,
		OnVisit:                visits.Add,
		Version:                Version,
	})
	cancelDial()
	if err != nil {
		fmt.Fprintln(os.Stderr, "run: connect to edge:", err)
		os.Exit(1)
	}
	defer c.Close()

	// Preview URL handed to the child up front (BEAMD_URL, allowed-hosts) since env
	// is immutable once it starts. Built from the edge's real URL shape (sent in
	// hello_ok; empty → hyphen for older edges), so self-host subdomain/flat
	// deployments get the right origin instead of a guessed hyphen host. The edge
	// still returns the authoritative host on register — which can additionally
	// carry a custom-domain primary that isn't knowable before the child starts.
	host := naming.Hostname(label, c.Slug(), c.BaseDomain(), naming.ParseShape(c.Shape()))
	publicURL := "https://" + host
	// Vite/Next allowed-hosts: the wildcard parent of the tunnel host —
	// `.<slug>.<base>` when namespaced, `.<base>` when flat. Derive it from
	// the host (drop the first label) so it's correct either way.
	baseSuffix := host
	if i := strings.IndexByte(host, '.'); i >= 0 {
		baseSuffix = host[i:]
	}

	// Make any framework reachable: inject --port/--host for the $PORT-ignorers.
	cmdArgs, _ = injectFrameworkFlags(cmdArgs, port)
	if hint := nextAllowedOriginsHint(cmdArgs, host); hint != "" && !*jsonOut {
		fmt.Fprintln(os.Stderr, hint)
	}

	// Run via sh so node_modules/.bin (on the augmented PATH) resolves the
	// command; its own process group lets us tear down the whole tree.
	child := exec.Command("sh", append([]string{"-c", `exec "$0" "$@"`}, cmdArgs...)...)
	child.Env = childEnv(port, publicURL, baseSuffix, ctx.Cwd)
	child.Stdin = os.Stdin
	child.Stderr = os.Stderr
	if *jsonOut {
		child.Stdout = os.Stderr // keep our stdout pure for the JSON object
	} else {
		child.Stdout = os.Stdout
	}
	child.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}

	if err := child.Start(); err != nil {
		fmt.Fprintln(os.Stderr, "run: start command:", err)
		os.Exit(1)
	}

	childExited := make(chan struct{})
	var childErr error
	go func() { childErr = child.Wait(); close(childExited) }()

	// Install the teardown handler *now*, before the (up-to-30s) wait — so a
	// Ctrl-C during startup still tears down the child instead of orphaning
	// the dev server. The child is in its own process group, so the terminal's
	// SIGINT reaches beamd, not the child; we forward it explicitly.
	// Closing the terminal counts too: it only reaches beamd, so without this
	// the dev server would keep running with nobody watching it.
	sigs := stopSignals()
	go func() {
		<-sigs
		if !*jsonOut {
			fmt.Fprintln(os.Stderr, "\nshutting down…")
		}
		_ = c.Close()
		killChild(child, childExited)
		os.Exit(0)
	}()

	// Wait for the child to bind $PORT, then register — so the URL only goes
	// live once the backend is actually up.
	if !waitListening(port, 30*time.Second, childExited) {
		select {
		case <-childExited:
			fmt.Fprintf(os.Stderr, "run: %q exited before listening on port %d: %v\n", cmdArgs[0], port, childErr)
		default:
			fmt.Fprintf(os.Stderr, "run: %q didn't listen on port %d within 30s\n", cmdArgs[0], port)
			killChild(child, childExited)
		}
		os.Exit(1)
	}

	url, err := c.Register(label, port)
	if err != nil {
		killChild(child, childExited)
		fmt.Fprintln(os.Stderr, "run: register tunnel:", err)
		if daemon.IsNameTaken(err) {
			fmt.Fprintln(os.Stderr, "run: choose another name with --as")
		}
		os.Exit(1)
	}
	held := holdTunnel(ctx.AgentSocket, c, label, url, port, visits)

	if *jsonOut {
		printOpenResult(openResult{URL: url, Name: label, Port: port, Slug: c.Slug(), BaseDomain: c.BaseDomain(), Update: updateTo(c.LatestVersion())})
	} else {
		fmt.Printf("%s  →  http://localhost:%d  (running: %s)\n\nYour link is live. Press Ctrl-C to close it and stop the command.\n", url, port, strings.Join(cmdArgs, " "))
		mentionUpdate(c.LatestVersion())
	}

	// Block until the command exits on its own or someone runs `beamd close`
	// (Ctrl-C is handled by the goroutine above, which exits the process).
	select {
	case <-childExited:
	case <-held.Closed():
		held.Release()
		if !*jsonOut {
			fmt.Fprintln(os.Stderr, "\nclosed by `beamd close`")
		}
		killChild(child, childExited)
		return
	}
	held.Release()
	if !*jsonOut {
		fmt.Fprintf(os.Stderr, "\ncommand exited: %v\n", childErr)
	}
	_ = c.Close()
	if ee, ok := childErr.(*exec.ExitError); ok {
		os.Exit(ee.ExitCode())
	}
}

// freePort grabs an ephemeral TCP port and releases it, returning the
// number so the wrapped command can bind it via $PORT.
func freePort() int {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		fmt.Fprintln(os.Stderr, "run: pick free port:", err)
		os.Exit(1)
	}
	defer ln.Close()
	return ln.Addr().(*net.TCPAddr).Port
}

// waitListening polls until something accepts TCP on port, returning true
// once it does, or false on timeout or the child exiting first.
func waitListening(port int, timeout time.Duration, childExited <-chan struct{}) bool {
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		select {
		case <-childExited:
			return false
		default:
		}
		conn, err := client.DialApp(200*time.Millisecond, port)
		if err == nil {
			_ = conn.Close()
			return true
		}
		time.Sleep(150 * time.Millisecond)
	}
	return false
}

// killChild signals the command's process group, escalating to SIGKILL if
// it doesn't exit promptly.
func killChild(cmd *exec.Cmd, exited <-chan struct{}) {
	if cmd.Process == nil {
		return
	}
	pgid := -cmd.Process.Pid // negative = the whole process group
	_ = syscall.Kill(pgid, syscall.SIGTERM)
	select {
	case <-exited:
	case <-time.After(3 * time.Second):
		_ = syscall.Kill(pgid, syscall.SIGKILL)
	}
}

// listCmd shows every tunnel open on this computer for the account: the
// background agent's detached ones and those held by `open` and `run` in their
// own processes. It never spawns an agent.
func listCmd(args []string) {
	fs := flag.NewFlagSet("list", flag.ExitOnError)
	jsonOut := fs.Bool("json", false, "print a JSON array of tunnels and nothing else")
	cf := addClientFlags(fs)
	_ = fs.Parse(hoistFlags(args, clientFlagValueNames()))

	rc := resolveContext(cf)

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	items, err := daemon.ListAll(ctx, rc.AgentSocket)
	if err != nil {
		fmt.Fprintln(os.Stderr, "list failed:", err)
		os.Exit(1)
	}

	if *jsonOut {
		_ = json.NewEncoder(os.Stdout).Encode(items)
		return
	}
	if len(items) == 0 {
		fmt.Println("(no tunnels)")
		return
	}
	for _, it := range items {
		health := "healthy"
		if !it.Healthy {
			health = "unhealthy"
		}
		where := ""
		if it.Foreground {
			where = "  (in a terminal)"
		}
		fmt.Printf("%-20s :%-5d  %s  %s%s\n", it.Name, it.Port, health, it.URL, where)
	}
}

// closeCmd tears down a tunnel by name, detached or not. Closing one held by a
// foreground command also stops that command. Idempotent: if no tunnel by that
// name exists, it's a no-op that still exits 0. Never spawns an agent.
func closeCmd(args []string) {
	fs := flag.NewFlagSet("close", flag.ExitOnError)
	jsonOut := fs.Bool("json", false, "print a JSON object {name,removed} and nothing else")
	cf := addClientFlags(fs)
	_ = fs.Parse(hoistFlags(args, clientFlagValueNames()))

	if fs.NArg() != 1 {
		fmt.Fprintln(os.Stderr, "usage: beamd close <name|port> [--json]")
		os.Exit(2)
	}
	name := fs.Arg(0)
	rc := resolveContext(cf)

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	removed, err := daemon.CloseAny(ctx, rc.AgentSocket, name, *cf.scope, rc.Scope)
	if port, perr := strconv.Atoi(name); perr == nil && err == nil && !removed {
		// Links aren't named after their port anymore, but it's what you typed
		// to open one.
		if other := rc.soleNameOn(port); other != "" {
			name = other
			removed, err = daemon.CloseAny(ctx, rc.AgentSocket, name, *cf.scope, rc.Scope)
		}
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "close failed:", err)
		os.Exit(1)
	}

	if *jsonOut {
		_ = json.NewEncoder(os.Stdout).Encode(struct {
			Name    string `json:"name"`
			Removed bool   `json:"removed"`
		}{name, removed})
		return
	}
	if removed {
		fmt.Printf("removed '%s'\n", name)
	} else {
		fmt.Printf("no tunnel named '%s'\n", name)
	}
}

// nameInUse reports whether a link open on this computer has the name.
func (ctx *tunnelContext) nameInUse(name string) bool {
	return slices.ContainsFunc(ctx.openLinks(), func(it daemon.ListItem) bool { return it.Name == name && it.Healthy })
}

// soleNameOn is the name of the one link to a port, or "" when none or several
// go there.
func (ctx *tunnelContext) soleNameOn(port int) string {
	name := ""
	for _, it := range ctx.openLinks() {
		if it.Port != port {
			continue
		}
		if name != "" {
			return ""
		}
		name = it.Name
	}
	return name
}

func (ctx *tunnelContext) openLinks() []daemon.ListItem {
	c, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	items, _ := daemon.ListAll(c, ctx.AgentSocket)
	return items
}

// statusCmd reports the background agent's state and connection health,
// for humans and (with --json) for callers reconciling state. Never
// spawns an agent.
func statusCmd(args []string) {
	fs := flag.NewFlagSet("status", flag.ExitOnError)
	jsonOut := fs.Bool("json", false, "print a JSON status object and nothing else")
	cf := addClientFlags(fs)
	_ = fs.Parse(hoistFlags(args, clientFlagValueNames()))

	rc := resolveContext(cf)
	server := rc.Server

	running := rc.AgentSocket != "" && daemon.IsRunning(rc.AgentSocket)
	slug := ""
	healthy := false
	var health *daemon.HealthzResponse
	if running {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		if h, err := daemon.NewLocalClient(rc.AgentSocket).Ping(ctx); err == nil {
			health = h
			slug = h.Slug
			healthy = h.Healthy
		}
		cancel()
	}

	waiting := 0
	if !running {
		if saved, err := daemon.LoadSaved(rc.AgentSocket); err == nil {
			waiting = len(saved.List())
		}
	}
	startsWithComputer := rc.keepsTunnels() && (running || waiting > 0) && service.Installed(agentName(rc.AgentSocket))

	var services map[string]int
	if rc.Project != nil {
		services = rc.Project.Services
	}
	latest := healthString(health, func(h *daemon.HealthzResponse) string { return h.LatestVersion })
	if *jsonOut {
		_ = json.NewEncoder(os.Stdout).Encode(struct {
			AgentRunning        bool           `json:"agentRunning"`
			AgentVersion        string         `json:"agentVersion,omitempty"`
			StartsWithComputer  bool           `json:"startsWithComputer"`
			Server              string         `json:"server"`
			Slug                string         `json:"slug"`
			Scope               string         `json:"scope"`
			Healthy             bool           `json:"healthy"`
			Transport           string         `json:"transport,omitempty"`
			ConfiguredTransport string         `json:"configuredTransport,omitempty"`
			FallbackCount       uint64         `json:"fallbackCount,omitempty"`
			LastFallbackReason  string         `json:"lastFallbackReason,omitempty"`
			ReconnectCount      uint64         `json:"reconnectCount,omitempty"`
			LastCloseReason     string         `json:"lastCloseReason,omitempty"`
			AccessProblem       string         `json:"accessProblem,omitempty"`
			ProjectFile         string         `json:"projectFile,omitempty"`
			Services            map[string]int `json:"services,omitempty"`
			Update              *updateInfo    `json:"update,omitempty"`
		}{
			AgentRunning:        running,
			AgentVersion:        healthString(health, func(h *daemon.HealthzResponse) string { return h.Version }),
			StartsWithComputer:  startsWithComputer,
			Server:              server,
			Slug:                slug,
			Scope:               rc.Scope,
			Healthy:             healthy,
			Transport:           healthString(health, func(h *daemon.HealthzResponse) string { return h.Transport }),
			ConfiguredTransport: healthString(health, func(h *daemon.HealthzResponse) string { return h.ConfiguredTransport }),
			FallbackCount:       healthUint(health, func(h *daemon.HealthzResponse) uint64 { return h.FallbackCount }),
			LastFallbackReason:  healthString(health, func(h *daemon.HealthzResponse) string { return h.LastFallbackReason }),
			ReconnectCount:      healthUint(health, func(h *daemon.HealthzResponse) uint64 { return h.ReconnectCount }),
			LastCloseReason:     healthString(health, func(h *daemon.HealthzResponse) string { return h.LastCloseReason }),
			AccessProblem:       healthString(health, func(h *daemon.HealthzResponse) string { return h.AccessProblem }),
			ProjectFile:         projectFileLocation(rc),
			Services:            services,
			Update:              updateTo(latest),
		})
		return
	}

	if server != "" {
		fmt.Printf("account: %s\n", server)
	}
	if rc.Scope != "" {
		fmt.Printf("scope:   %s\n", rc.Scope)
	}
	if line := projectStatusLine(rc); line != "" {
		fmt.Printf("project: %s\n", line)
	}
	if names := serviceNames(rc.Project); len(names) > 0 {
		parts := make([]string, len(names))
		for i, n := range names {
			parts[i] = fmt.Sprintf("%s→%d", n, rc.Project.Services[n])
		}
		fmt.Printf("services: %s\n", strings.Join(parts, ", "))
	}
	fmt.Printf("agent:   %s%s\n", boolWord(running, "running", "not running"), boolWord(startsWithComputer, ", starts with this computer", ""))
	if waiting > 0 {
		fmt.Printf("         %s waiting for it. Run `beamd reload` to start it\n", countTunnels(waiting))
	}
	if health != nil && rc.keepsTunnels() && health.Version != Version {
		fmt.Printf("         %s\n", olderAgent(health.Version))
	}
	if u := updateTo(latest); u != nil {
		fmt.Printf("update:  %s\n", u)
	}
	if slug != "" {
		fmt.Printf("slug:    %s\n", slug)
	}
	if running {
		fmt.Printf("tunnel:  %s\n", boolWord(healthy, "connected", "disconnected"))
		if health != nil && health.Transport != "" {
			fmt.Printf("transport: %s\n", health.Transport)
		}
		if health != nil && health.AccessProblem != "" {
			fmt.Printf("problem: %s\n", sentence(health.AccessProblem))
			fmt.Println("         still trying, up to 5 minutes apart; after a new login or key, run `beamd reload`")
		}
	}
}

func healthString(h *daemon.HealthzResponse, get func(*daemon.HealthzResponse) string) string {
	if h == nil {
		return ""
	}
	return get(h)
}

func healthUint(h *daemon.HealthzResponse, get func(*daemon.HealthzResponse) uint64) uint64 {
	if h == nil {
		return 0
	}
	return get(h)
}

func boolWord(b bool, yes, no string) string {
	if b {
		return yes
	}
	return no
}

// projectFileLocation is the path to the discovered project file — just
// "beamd.yaml" when it's in the cwd, otherwise the full path to the dir it was
// found in. "" when no project file is in effect.
func projectFileLocation(rc *tunnelContext) string {
	if rc.Project == nil {
		return ""
	}
	if rc.ProjectDir == "" || rc.ProjectDir == rc.Cwd {
		return config.ProjectFile
	}
	return filepath.Join(rc.ProjectDir, config.ProjectFile)
}

// projectStatusLine renders the active project file plus the fields it pins,
// e.g. `beamd.yaml (scope=trey, server=staging.beamd.run)`. Makes the otherwise
// invisible file visible during normal use.
func projectStatusLine(rc *tunnelContext) string {
	loc := projectFileLocation(rc)
	if loc == "" {
		return ""
	}
	var pins []string
	if rc.Project.Server != "" {
		pins = append(pins, "server="+rc.Project.Server)
	}
	if rc.Project.Scope != "" {
		pins = append(pins, "scope="+rc.Project.Scope)
	}
	if rc.Project.Name != "" {
		pins = append(pins, "name="+rc.Project.Name)
	}
	if rc.Project.From != "" {
		pins = append(pins, "from="+rc.Project.From)
	}
	if len(pins) == 0 {
		return loc
	}
	return loc + " (" + strings.Join(pins, ", ") + ")"
}

// keepsTunnels reports whether this account's detached tunnels stay open until
// they're closed. With an explicit --config the calling app decides that: it
// owns the agent and reopens what it needs (docs/consuming-beamd.md).
func (ctx *tunnelContext) keepsTunnels() bool { return ctx.Account != nil }

// agentName identifies an account's agent to the service manager.
func agentName(agentSocket string) string {
	return strings.TrimSuffix(filepath.Base(agentSocket), ".sock")
}

// ensureAgent makes sure the account's background agent (the long-lived worker
// that holds the detached tunnels) is running and returns a client to it.
func ensureAgent(tc *tunnelContext, insecure bool) *daemon.LocalClient {
	lc, err := connectAgent(tc, insecure)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	return lc
}

// connectAgent is ensureAgent for the MCP server, which has to stay up and tell
// its client what went wrong.
func connectAgent(tc *tunnelContext, insecure bool) (*daemon.LocalClient, error) {
	if !daemon.IsRunning(tc.AgentSocket) {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if err := startAgent(ctx, tc, insecure); err != nil {
			err = fmt.Errorf("agent not available: %w", err)
			// The spawned agent logs its actual failure (bad token, unreachable
			// edge, …) to agent.log and exits; without this the user only ever
			// sees "did not start within 5s" and debugs the wrong layer.
			if tail := agentLogTail(3); tail != "" {
				err = fmt.Errorf("%w\nrecent agent log:\n%s", err, tail)
			}
			return nil, err
		}
	}
	return daemon.NewLocalClient(tc.AgentSocket), nil
}

func startAgent(ctx context.Context, tc *tunnelContext, insecure bool) error {
	exe, err := os.Executable()
	if err != nil {
		return fmt.Errorf("locate executable: %w", err)
	}
	args := []string{"agent", "--socket", tc.AgentSocket, "--config", tc.ConfigPath}
	var env []string
	if insecure {
		// A one-off --insecure; the config field would otherwise be the only
		// way to set it for detached use.
		env = append(env, "BEAMD_INSECURE=1")
	}

	if tc.keepsTunnels() {
		// Tunnels saved from before keep the organization they are in. If this
		// command wants another one, the agent says so.
		saved, err := daemon.LoadSaved(tc.AgentSocket)
		if err != nil {
			return err
		}
		if saved == nil || len(saved.Tunnels) == 0 {
			if err := (&daemon.Saved{Scope: tc.Scope}).Save(tc.AgentSocket); err != nil {
				return err
			}
		}
		args = append(args, "--keep")
		if err := service.Start(ctx, service.Agent{
			Name: agentName(tc.AgentSocket), Exe: exe, Args: args, Env: append(env, agentSettings()...),
		}); err == nil {
			return daemon.WaitRunning(ctx, tc.AgentSocket)
		} else {
			slog.Debug("the agent won't start with the computer", "err", err.Error())
		}
	} else if tc.Scope != "" {
		env = append(env, "BEAMD_SCOPE="+tc.Scope)
	}

	if err := daemon.Spawn(exe, args, env); err != nil {
		return err
	}
	return daemon.WaitRunning(ctx, tc.AgentSocket)
}

// agentSettings are the settings from this command's environment that the agent
// has to keep. A service doesn't inherit them.
func agentSettings() []string {
	var env []string
	for _, key := range []string{config.TransportEnvVar, config.YamuxWindowEnvVar, "SSL_CERT_FILE", "SSL_CERT_DIR"} {
		if v, ok := os.LookupEnv(key); ok {
			env = append(env, key+"="+v)
		}
	}
	return env
}

func olderAgent(version string) string {
	if version == "" {
		version = "an older version"
	}
	return fmt.Sprintf("the background agent still runs %s. `beamd reload` updates it and keeps your tunnels", version)
}

func countTunnels(n int) string {
	if n == 1 {
		return "1 tunnel is"
	}
	return fmt.Sprintf("%d tunnels are", n)
}

// agentLogTail returns the last n lines of the agent log, indented for
// display, or "" if the log can't be read.
func agentLogTail(n int) string {
	path, err := defaultAgentLogPath()
	if err != nil {
		return ""
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	lines := strings.Split(strings.TrimRight(string(b), "\n"), "\n")
	if len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	for i, l := range lines {
		lines[i] = "  " + l
	}
	return strings.Join(lines, "\n")
}

// agentCmd runs the background worker. It is spawned internally by the
// client subcommands (via ensureAgent); it is not meant to be run by
// hand.
func agentCmd(args []string) {
	fs := flag.NewFlagSet("agent", flag.ExitOnError)
	socket := fs.String("socket", "", "unix socket path")
	configPath := fs.String("config", os.Getenv("BEAMD_CONFIG"), "client config path")
	keep := fs.Bool("keep", false, "save the tunnels and bring them back on the next start")
	_ = fs.Parse(args)

	if *configPath == "" {
		*configPath = defaultConfigPath()
	}

	logPath, _ := defaultAgentLogPath()
	if info, err := os.Stat(logPath); err == nil && info.Size() > 10<<20 {
		_ = os.Rename(logPath, logPath+".old")
	}
	logOut := os.Stderr
	if f, err := os.OpenFile(logPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600); err == nil {
		logOut = f
	}
	slog.SetDefault(slog.New(slog.NewJSONHandler(logOut, nil)))

	// A service that fails is started again. What fails below fails the same way
	// every time, so there it ends as if it was done.
	giveUp := 1
	var saved *daemon.Saved
	if *keep {
		giveUp = 0
		var err error
		if saved, err = daemon.LoadSaved(*socket); err != nil {
			slog.Error("load saved tunnels", "err", err.Error())
			os.Exit(giveUp)
		}
		if saved == nil {
			slog.Info("agent: no tunnels to keep open")
			return
		}
	}

	cfg, err := config.LoadClient(*configPath)
	if err != nil {
		slog.Error("load config", "err", err.Error())
		os.Exit(giveUp)
	}
	cfg.Server = normalizeServerAddr(cfg.Server) // tolerate a port-less server:
	if cfg.Server == "" || cfg.Token == "" {
		slog.Error("missing server or token; run `beamd login` first")
		os.Exit(giveUp)
	}
	if *socket == "" {
		*socket = cfg.AgentSocket
	}

	insecure := cfg.InsecureSkipVerify || os.Getenv("BEAMD_INSECURE") == "1"
	scope := os.Getenv("BEAMD_SCOPE")
	if saved != nil {
		scope = saved.Scope
	}

	// Resolve the yamux stream window once at agent startup and reuse it across
	// reconnects (§8.1). A present-invalid value is fatal; log the effective one.
	yamuxWindow, err := config.ResolveYamuxWindow()
	if err != nil {
		slog.Error("yamux stream window", "err", err.Error())
		os.Exit(giveUp)
	}
	if err := config.ValidateAgentYamuxWindow(yamuxWindow); err != nil {
		slog.Error("yamux stream window exposure", "err", err.Error())
		os.Exit(giveUp)
	}
	transportMode, err := config.ResolveClientTransport(cfg)
	if err != nil {
		slog.Error("transport", "err", err.Error())
		os.Exit(giveUp)
	}
	slog.Info("agent starting",
		"version", Version,
		"socket", *socket,
		"transport", transportMode,
		"yamux_stream_window_bytes", yamuxWindow,
	)

	opts := client.Options{
		InsecureSkipVerify:     insecure,
		Scope:                  scope,
		YamuxStreamWindowBytes: yamuxWindow,
		Transport:              transportMode,
		Version:                Version,
	}
	visits := &daemon.Visits{}
	opts.OnVisit = visits.Add
	var c *client.Client
	if n := len(saved.List()); n > 0 {
		slog.Info("agent: bringing tunnels back", "count", n)
		c, err = client.Resume(cfg.Server, cfg.Token, saved.ClientTunnels(), opts)
	} else {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		c, err = client.Connect(ctx, cfg.Server, cfg.Token, opts)
		cancel()
		if err != nil && saved != nil {
			_ = daemon.ForgetSaved(*socket) // there's nothing to come back for
		}
	}
	if err != nil {
		slog.Error("connect to edge failed", "err", err.Error())
		os.Exit(giveUp)
	}
	defer c.Close()

	d := daemon.New(c, *socket)
	d.SetVersion(Version)
	d.ShowVisits(visits)
	if saved != nil {
		d.Keep(*saved)
	}

	sigs := make(chan os.Signal, 1)
	signal.Notify(sigs, syscall.SIGTERM, syscall.SIGINT)
	go func() {
		<-sigs
		slog.Info("agent: shutdown signal received")
		_ = d.Shutdown(context.Background())
	}()

	if err := d.Serve(); err != nil {
		slog.Error("agent serve", "err", err.Error())
		os.Exit(1)
	}
}

func defaultAgentLogPath() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, ".beamd", "agent.log"), nil
}
