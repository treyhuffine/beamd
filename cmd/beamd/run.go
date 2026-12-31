package main

// `beamd run` starts an app and gives it a link. It wraps any command, so it fits
// in front of the one in a package.json script, and without a command it runs the
// project's own dev script.
//
// The app decides where it listens. Some take the port from $PORT, some from a
// flag and some always use their own, so run looks at what the command opened
// instead of trusting that it did as told.

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"hash/crc32"
	"net"
	"os"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"time"

	"golang.org/x/term"

	"github.com/dynamismlabs/beamd/internal/client"
	"github.com/dynamismlabs/beamd/internal/daemon"
	"github.com/dynamismlabs/beamd/internal/localapp"
	"github.com/dynamismlabs/beamd/internal/naming"
)

func runCmd(args []string) {
	valueFlags := clientFlagValueNames("as", "name", "from", "port", "code")
	flags, name, words, literal := splitRunArgs(args, valueFlags)

	fs := flag.NewFlagSet("run", flag.ExitOnError)
	asFlag := fs.String("as", name, "name for the link (default: your project)")
	fs.StringVar(asFlag, "name", name, "same as --as")
	fromFlag := fs.String("from", "", "derive the name from: port | dir | repo | branch | worktree")
	portFlag := fs.Int("port", 0, "port your app should use, passed to it as $PORT (default: its usual one)")
	jsonOut := fs.Bool("json", false, "print one JSON object describing the link, and nothing else")
	code := addCodeFlag(fs)
	insecure := fs.Bool("insecure", false, "skip edge TLS verification (self-signed dev edges only)")
	cf := addClientFlags(fs)
	_ = fs.Parse(flags)
	if *portFlag < 0 || *portFlag > 65535 {
		fmt.Fprintf(os.Stderr, "invalid port: %d\n", *portFlag)
		os.Exit(2)
	}

	cwd, _ := os.Getwd()
	cmd, err := findCommand(words, literal, cwd)
	if err != nil {
		fmt.Fprintln(os.Stderr, "beamd: "+err.Error())
		os.Exit(2)
	}
	if linksOff() {
		cmd.replaceUs(cwd)
	}

	// A package script is how everyone on a project starts it. There the app has
	// to start with or without a link: offline, in CI and for someone who never
	// logged in to Beamd.
	appFirst := inPackageScript() && !*jsonOut
	noLink := func(why string) {
		if appFirst {
			fmt.Fprintf(os.Stderr, "beamd: no link this time. %s\n\n", sentence(why))
			cmd.replaceUs(cwd)
		}
		fmt.Fprintln(os.Stderr, "run: "+why)
		os.Exit(1)
	}

	ctx := resolveContext(cf)
	if appFirst && ctx.Client == nil && *code == "" {
		if ctx.loginServer != "" {
			noLink(fmt.Sprintf("this computer isn't logged in, run `%s login` once to get one", self()))
		}
		noLink(ctx.authErr)
	}
	cfg := ctx.mustLogin("open your link", *code, *insecure)

	// The command gets its URL before it starts, so settle the name now.
	label, spare, err := resolveLabel(*asFlag, *fromFlag, ctx, *portFlag)
	if err != nil {
		fmt.Fprintln(os.Stderr, "name:", err)
		os.Exit(2)
	}
	names := []string{label}
	if spare != "" {
		names = ctx.freeNames(label)
	}
	label = names[0]

	port := *portFlag
	switch {
	case port != 0:
	case label == naming.LabelFromPort(0): // --from port
		port = freePort()
		label, names = naming.LabelFromPort(port), nil
	case !cmd.several && !cmd.movesItself:
		port = steadyPort(label)
	}

	quietClientLogs()

	// Connect before starting the command, so that a login that ended or an edge
	// out of reach shows at once and not after the app has booted.
	visits := &daemon.Visits{}
	printed := make(chan struct{}) // closed once the link is on screen
	dialCtx, cancelDial := context.WithTimeout(context.Background(), 30*time.Second)
	c, err := client.Connect(dialCtx, cfg.Server, cfg.Token, client.Options{
		InsecureSkipVerify:     *insecure || cfg.InsecureSkipVerify,
		Scope:                  ctx.Scope,
		YamuxStreamWindowBytes: mustYamuxWindow(),
		Transport:              mustTransport(cfg),
		OnAccessChange:         reportAccessChange,
		OnVisit:                visits.Add,
		OnNotice:               printNotices(printed),
		Version:                Version,
	})
	cancelDial()
	if why, ok := client.Refused(err); ok {
		noLink(why)
	}
	if err != nil {
		if why := new(net.OpError); appFirst && errors.As(err, &why) {
			noLink("couldn't reach " + strings.TrimSuffix(ctx.Server, ":443"))
		}
		noLink("couldn't connect to the edge: " + err.Error())
	}
	defer c.Close()

	// The command needs its URL in its environment, which can't change once it
	// runs. Built from the edge's real URL shape (sent in hello_ok; empty → hyphen
	// for older edges), so self-host subdomain/flat deployments get the right
	// origin. The edge still returns the authoritative host on register, which can
	// carry a custom-domain primary that isn't knowable before.
	host := naming.Hostname(label, c.Slug(), c.BaseDomain(), naming.ParseShape(c.Shape()))
	// Dev servers that check the host get everything under the same parent:
	// `.<slug>.<base>` when namespaced, `.<base>` when flat.
	siblings := host
	if i := strings.IndexByte(host, '.'); i >= 0 {
		siblings = host[i:]
	}

	if port != 0 {
		// Make the $PORT-ignorers use it too.
		cmd.args, _ = injectFrameworkFlags(cmd.args, port)
	}
	if hint := nextAllowedOriginsHint(cmd.words(), cwd); hint != "" && !*jsonOut {
		fmt.Fprintln(os.Stderr, hint)
	}

	app, err := cmd.start(childEnv(port, "https://"+host, siblings, cwd), *jsonOut)
	if err != nil {
		fmt.Fprintln(os.Stderr, "run: start command:", err)
		os.Exit(1)
	}

	// Watch for Ctrl-C before the wait below, which can take a while.
	var stopping atomic.Bool
	sigs := stopSignals()
	go func() {
		sig := <-sigs
		stopping.Store(true)
		if !*jsonOut {
			fmt.Fprintln(os.Stderr, "\nshutting down…")
		}
		_ = c.Close()
		app.stop(sig != syscall.SIGTERM)
		os.Exit(0)
	}()

	// Ctrl-C reaches the command as well, and it may be gone before we act on it.
	// Then there's nothing to say about how it ended: the lines above exit.
	unlessStopping := func() {
		time.Sleep(100 * time.Millisecond)
		if stopping.Load() {
			select {}
		}
	}

	wait := appWait{port: port, trusted: !cmd.launcher, framework: cmd.movesItself}
	if *jsonOut {
		// Whoever reads JSON waits for it, so there's an end to that.
		wait.limit = slowStart
	} else {
		wait.slow = func(open []localapp.Listener) {
			if len(open) > 0 {
				fmt.Fprintf(os.Stderr, "\nbeamd: your app listens on port %d, but it doesn't answer like a website. The link opens as soon as it does.\n"+
					"beamd: if that's HTTPS, let it use plain HTTP. The link has HTTPS either way.\n", open[0].Port)
				return
			}
			fmt.Fprintf(os.Stderr, "\nbeamd: still waiting for your app to listen on a port. The link opens as soon as it does.\n"+
				"beamd: if it runs in a container, use `%s open <port>` instead.\n", self())
		}
	}
	found, others, err := wait.find(app)
	if err != nil {
		unlessStopping()
		app.stop(false)
		if appFirst {
			os.Exit(app.code())
		}
		fmt.Fprintf(os.Stderr, "run: %q %v\n", strings.Join(cmd.args, " "), err)
		os.Exit(max(app.code(), 1))
	}

	url, err := c.RegisterAt(label, found.Host, found.Port)
	for _, next := range names {
		if !daemon.IsNameTaken(err) {
			break
		}
		if next == label {
			continue
		}
		// Another computer has it.
		label = next
		url, err = c.RegisterAt(label, found.Host, found.Port)
	}
	switch {
	case err != nil && appFirst:
		_ = c.Close()
		fmt.Fprintf(os.Stderr, "\nbeamd: no link this time. %s\n", sentence(err.Error()))
		<-app.exited
		unlessStopping()
		os.Exit(app.code())
	case err != nil:
		app.stop(false)
		fmt.Fprintln(os.Stderr, "run: register tunnel:", err)
		if daemon.IsNameTaken(err) {
			fmt.Fprintln(os.Stderr, "run: choose another name with --as")
		}
		os.Exit(1)
	}
	held := holdTunnel(ctx.AgentSocket, c, label, url, found.Port, visits)

	if *jsonOut {
		printOpenResult(openResult{URL: url, Name: label, Port: found.Port, Slug: c.Slug(), BaseDomain: c.BaseDomain(), Notice: c.Notice(), Update: updateTo(c.LatestVersion())})
	} else {
		fmt.Printf("\n%s  →  http://localhost:%d  (running: %s)\n\nYour link is live. Press Ctrl-C to close it and stop the command.\n", url, found.Port, strings.Join(cmd.args, " "))
		for _, o := range others {
			fmt.Printf("Also running on port %d. For a link to that one: %s open %d\n", o.Port, self(), o.Port)
		}
		mentionUpdate(c.LatestVersion())
		mentionSkill()
		fmt.Println()
	}
	close(printed)

	// Block until the command ends on its own or someone runs `beamd close`
	// (Ctrl-C is handled above, which exits the process).
	select {
	case <-app.exited:
		unlessStopping()
	case <-held.Closed():
		held.Release()
		if !*jsonOut {
			fmt.Fprintln(os.Stderr, "\nclosed by `beamd close`")
		}
		app.stop(false)
		return
	}
	held.Release()
	_ = c.Close()
	if !*jsonOut && app.err != nil {
		fmt.Fprintf(os.Stderr, "\ncommand exited: %v\n", app.err)
	}
	os.Exit(app.code())
}

// splitRunArgs tells run's own flags from the command, the way env and sudo do:
// the command starts at the first word that isn't a flag. `run web -- vite` is
// the older form, with a name and a "--" that ends run's part. literal is true
// after a "--", when the words can't be the name of a script.
func splitRunArgs(args []string, valueFlags map[string]bool) (flags []string, name string, command []string, literal bool) {
	first := skipFlags(args, valueFlags)
	flags, rest := args[:first], args[first:]
	if len(rest) == 0 {
		return flags, "", nil, false
	}
	if rest[0] == "--" {
		return flags, "", rest[1:], true
	}
	if end := slices.Index(rest, "--"); end > 0 && end < len(rest)-1 && !strings.HasPrefix(rest[end+1], "-") {
		// Only flags between the first word and the "--" make it a name.
		if between := rest[1:end]; skipFlags(between, valueFlags) == len(between) {
			return slices.Concat(flags, between), rest[0], rest[end+1:], true
		}
	}
	return flags, "", rest, false
}

// skipFlags counts the arguments up to the first one that isn't a flag or the
// value of one.
func skipFlags(args []string, valueFlags map[string]bool) int {
	i := 0
	for i < len(args) && args[i] != "--" && len(args[i]) > 1 && args[i][0] == '-' {
		if valueFlags[strings.TrimLeft(args[i], "-")] {
			i++
		}
		i++
	}
	return min(i, len(args))
}

// linksOff reports whether BEAMD=0 turned links off, by hand or because another
// `beamd run` around this one already has the link.
func linksOff() bool {
	return slices.Contains([]string{"0", "false", "off", "no"}, strings.ToLower(os.Getenv("BEAMD")))
}

// inPackageScript reports whether npm, pnpm, yarn or bun started us from a
// package.json script. npx says it's a script too.
func inPackageScript() bool {
	return os.Getenv("npm_lifecycle_event") != "" && os.Getenv("npm_command") != "exec"
}

// freeNames is name and the numbered ones after it, without those that a link on
// this computer already has.
func (ctx *tunnelContext) freeNames(name string) []string {
	var free []string
	links := ctx.openLinks()
	for n := 1; n < 10; n++ {
		candidate := name
		if n > 1 {
			candidate += "-" + strconv.Itoa(n)
		}
		if !slices.ContainsFunc(links, func(it daemon.ListItem) bool { return it.Name == candidate && it.Healthy }) {
			free = append(free, candidate)
		}
	}
	if len(free) == 0 {
		return []string{name}
	}
	return free
}

// steadyPort is a free port that stays the same for a name, so that the app keeps
// its local address, and with it what the browser stored for it.
func steadyPort(name string) int {
	const first, count = 4000, 1000
	start := int(crc32.ChecksumIEEE([]byte(name)) % count)
	for i := range count {
		port := first + (start+i)%count
		if ln, err := net.Listen("tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(port))); err == nil {
			_ = ln.Close()
			// An app on every address doesn't stop us from listening on this one.
			if !daemon.AppAnswers(port) {
				return port
			}
		}
	}
	return freePort()
}

// child is the command while it runs.
type child struct {
	cmd    *exec.Cmd
	exited chan struct{}
	err    error // how it ended, once exited is closed
	shared bool  // it's in our process group
}

// start runs the command. It keeps the terminal, because dev servers read keys
// from it. For that it has to share our process group: in one of its own the
// first key would suspend it.
func (cmd *command) start(env []string, jsonOut bool) (*child, error) {
	x := exec.Command("sh", append([]string{"-c", `exec "$0" "$@"`}, cmd.args...)...)
	x.Env = env
	x.Stdin = os.Stdin
	x.Stdout = os.Stdout
	x.Stderr = os.Stderr
	if jsonOut {
		x.Stdout = os.Stderr // our stdout is for the JSON alone
	}
	c := &child{cmd: x, exited: make(chan struct{}), shared: term.IsTerminal(int(os.Stdin.Fd()))}
	x.SysProcAttr = &syscall.SysProcAttr{Setpgid: !c.shared}
	if err := x.Start(); err != nil {
		return nil, err
	}
	go func() {
		c.err = x.Wait()
		close(c.exited)
	}()
	return c, nil
}

// replaceUs turns this process into the command, without a link.
func (cmd *command) replaceUs(cwd string) {
	env := append(slices.DeleteFunc(os.Environ(), func(kv string) bool { return strings.HasPrefix(kv, "PATH=") }), "PATH="+augmentPath(cwd))
	err := syscall.Exec("/bin/sh", append([]string{"sh", "-c", `exec "$0" "$@"`}, cmd.args...), env)
	fmt.Fprintln(os.Stderr, "run: start command:", err)
	os.Exit(1)
}

// stop ends the command and everything it started. told means that it heard so
// already: Ctrl-C and a closing terminal reach the whole group, and a second
// signal makes some programs drop what they're finishing.
func (c *child) stop(told bool) {
	if told && c.shared && c.endsWithin(5*time.Second) {
		return
	}
	c.signal(syscall.SIGTERM)
	if !c.endsWithin(3 * time.Second) {
		c.signal(syscall.SIGKILL)
	}
}

func (c *child) signal(sig syscall.Signal) {
	if !c.shared {
		_ = syscall.Kill(-c.cmd.Process.Pid, sig)
		return
	}
	for pid := range localapp.Tree(c.cmd.Process.Pid) {
		_ = syscall.Kill(pid, sig)
	}
}

func (c *child) endsWithin(d time.Duration) bool {
	select {
	case <-c.exited:
		return true
	case <-time.After(d):
		return false
	}
}

// code is what the command exited with.
func (c *child) code() int {
	if !c.endsWithin(time.Second) {
		return 1
	}
	var exit *exec.ExitError
	switch {
	case c.err == nil:
		return 0
	case errors.As(c.err, &exit) && exit.ExitCode() >= 0:
		return exit.ExitCode()
	}
	return 1
}

// slowStart is when an app takes long enough to start that someone may wonder.
const slowStart = 30 * time.Second

// An app is chosen once nothing new started listening for settle. A command that
// only opened ports without pages gets longer: an API is often up before the
// website next to it.
const (
	settle       = 1500 * time.Millisecond
	settleNoPage = 5 * time.Second
)

// appWait is how to wait for a command's app.
type appWait struct {
	port      int                       // the port we asked for, 0 when we didn't
	trusted   bool                      // whatever answers there is the app
	framework bool                      // it's one dev server, so its first page is the app
	limit     time.Duration             // when to give up, 0 for never
	slow      func([]localapp.Listener) // called once after slowStart, with what's open so far
}

// find returns the app that a visitor should see, and the command's other
// websites if there are any.
func (w appWait) find(c *child) (app localapp.Listener, others []localapp.Listener, err error) {
	start := time.Now()
	var seen []localapp.Listener
	var looked, changed, ask time.Time
	for {
		if c.endsWithin(150 * time.Millisecond) {
			return app, nil, errors.New("ended before it listened on a port")
		}
		now := time.Now()
		if w.limit > 0 && now.Sub(start) > w.limit {
			return app, nil, fmt.Errorf("didn't listen on a port within %s", w.limit)
		}
		if w.slow != nil && now.Sub(start) > slowStart {
			w.slow(seen)
			w.slow = nil
		}
		planned := w.port != 0 && daemon.AppAnswers(w.port)
		if planned && w.trusted {
			return localapp.Listener{Port: w.port}, nil, nil
		}
		if now.Sub(looked) < 500*time.Millisecond {
			continue
		}
		looked = now
		found := localapp.StartedBy(c.cmd.Process.Pid)
		isPlanned := func(l localapp.Listener) bool { return l.Port == w.port }
		// Dev servers open random ports for their own use.
		isSure := func(l localapp.Listener) bool { return isPlanned(l) || w.framework && !l.RandomPort() }
		if planned && !slices.ContainsFunc(found, isPlanned) {
			found = append(found, localapp.Listener{Port: w.port}) // in a container, say
		}
		if !slices.Equal(found, seen) {
			seen, changed, ask = found, now, now
			if !slices.ContainsFunc(seen, isSure) {
				ask = changed.Add(settle)
			}
		}
		if len(seen) == 0 || now.Before(ask) {
			continue
		}
		// Every question ends up in the app's log, so ask as rarely as it takes:
		// at once on a port that must be it, when things settled, and at the end.
		quiet := now.Sub(changed)
		switch {
		case quiet < settle:
			ask = changed.Add(settle)
		case quiet < settleNoPage:
			ask = changed.Add(settleNoPage)
		default:
			ask = now.Add(settleNoPage)
		}
		ctx, cancel := context.WithTimeout(context.Background(), slowStart)
		best, pages := localapp.Websites(ctx, seen)
		cancel()
		if len(best) == 0 {
			continue
		}
		i := max(slices.IndexFunc(best, isPlanned), 0)
		if quiet >= settleNoPage || pages && (quiet >= settle || isSure(best[i])) {
			return best[i], slices.Concat(best[:i], best[i+1:]), nil
		}
	}
}
