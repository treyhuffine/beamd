package main

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/dynamismlabs/beamd/internal/localapp"
)

// openTarget is what `beamd open` gives a link when nobody said a port.
type openTarget struct {
	app    localapp.Listener
	dir    string // the folder the app runs in, when that isn't this one
	start  bool   // nothing runs here yet, so start the project
	sample bool   // the sample page
}

// opener is how much `beamd open` can offer besides an app that runs here.
type opener struct {
	cwd    string
	asks   bool // someone at a terminal can answer
	detach bool // the link has to outlive the command
	isNew  bool // this computer isn't logged in yet, so it's likely their first link
}

// find is the app `beamd open` means when nobody said a port: the one running from
// this folder. It never guesses between several, or takes one from another folder
// unasked, because a link is public. Someone at a terminal picks one, and everyone
// else gets the commands to choose from.
//
// It also has to look like an app. Editors and coding agents run helpers in the
// project folder that answer on a random port.
func (o opener) find() (openTarget, error) {
	here, rest := localapp.Near(o.cwd)
	// A dev server can take a while to build its first page.
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	apps, pages := localapp.Websites(ctx, here)
	if !pages {
		apps = slices.DeleteFunc(apps, localapp.Listener.RandomPort)
	}
	switch {
	case len(apps) == 1:
		return openTarget{app: apps[0]}, nil
	case len(apps) > 1 && o.asks:
		app, _, err := pickApp("Several apps are running from this folder:", o.cwd, apps, false)
		return openTarget{app: app}, err
	case len(apps) > 1:
		return openTarget{}, errors.New("beamd: several apps are running from this folder. Say which one:\n\n" + openCommands(o.cwd, apps))
	}

	if script := findPackage(o.cwd).startScript(); script != "" && o.asks && !o.detach {
		start := strings.Join(findPackage(o.cwd).run(script).args, " ")
		if yes(fmt.Sprintf("Your app isn't running yet. Start it with `%s` and open its link?", start)) {
			return openTarget{start: true}, nil
		}
		return openTarget{}, o.noApp()
	}

	elsewhere := runningElsewhere(ctx)
	offerSample := o.isNew && !o.detach
	if o.asks && len(elsewhere) > 0 {
		app, sample, err := pickApp("No app is running from this folder, but these are on this computer:", o.cwd, elsewhere, offerSample)
		return openTarget{app: app, dir: app.Dir, sample: sample}, err
	}
	if o.asks && offerSample && yes("No app is running on this computer yet. Try it with a sample page?") {
		return openTarget{sample: true}, nil
	}

	err := o.noApp()
	project := slices.Concat(here, rest)
	if len(project) > 0 {
		err = fmt.Errorf("%w\n\nThese are running in the project too:\n\n%s", err, openCommands(o.cwd, project))
	}
	elsewhere = slices.DeleteFunc(elsewhere, func(l localapp.Listener) bool {
		return slices.ContainsFunc(project, func(p localapp.Listener) bool { return p.Port == l.Port })
	})
	if len(elsewhere) > 0 {
		err = fmt.Errorf("%w\n\nThese are running from other folders:\n\n%s", err, openCommands(o.cwd, elsewhere))
	}
	return openTarget{}, err
}

// runningElsewhere is every app on this computer with a page to show. Other
// programs have a port too, so an API has to be asked for by its port.
func runningElsewhere(ctx context.Context) []localapp.Listener {
	apps, pages := localapp.Websites(ctx, localapp.Everywhere())
	if !pages {
		return nil
	}
	return slices.DeleteFunc(apps, localapp.Listener.RandomPort)
}

func (o opener) noApp() error {
	start := self() + " run"
	if findPackage(o.cwd).startScript() == "" {
		start += " <command>"
	}
	msg := fmt.Sprintf("beamd: no app is running from this folder. To start it and open its link:\n\n  %s\n\n"+
		"If it runs somewhere else, such as in a container, say which port it's on:\n\n  %s open 3000", start, self())
	if o.asks {
		msg += fmt.Sprintf("\n\nNo app at hand? Try it with a sample page:\n\n  %s open --sample", self())
	}
	return errors.New(msg)
}

func openCommands(cwd string, apps []localapp.Listener) string {
	var b strings.Builder
	w := tabwriter.NewWriter(&b, 0, 0, 3, ' ', 0)
	for _, a := range apps {
		_, _ = fmt.Fprintf(w, "  %s open %d\t%s\n", self(), a.Port, describe(cwd, a))
	}
	_ = w.Flush()
	return strings.TrimRight(b.String(), "\n")
}

// pickApp asks which app to open, or whether to open the sample page when that's
// one of the choices.
func pickApp(title, cwd string, apps []localapp.Listener, offerSample bool) (app localapp.Listener, sample bool, err error) {
	w := tabwriter.NewWriter(os.Stderr, 0, 0, 3, ' ', 0)
	_, _ = fmt.Fprintln(w, title)
	for i, a := range apps {
		_, _ = fmt.Fprintf(w, "  %d\tport %d\t%s\n", i+1, a.Port, describe(cwd, a))
	}
	if offerSample {
		_, _ = fmt.Fprintf(w, "  %d\tsample\ta page to try it with\n", len(apps)+1)
	}
	_ = w.Flush()
	in := bufio.NewReader(os.Stdin)
	for {
		fmt.Fprint(os.Stderr, "Which one? [1] ")
		line, err := in.ReadString('\n')
		if err != nil {
			return localapp.Listener{}, false, errors.New("")
		}
		line = strings.TrimSpace(line)
		if line == "" {
			return apps[0], false, nil
		}
		n, _ := strconv.Atoi(line)
		for i, a := range apps {
			if n == i+1 || n == a.Port {
				return a, false, nil
			}
		}
		if offerSample && n == len(apps)+1 {
			return localapp.Listener{}, true, nil
		}
	}
}

// yes asks a question that Enter agrees to.
func yes(question string) bool {
	fmt.Fprintf(os.Stderr, "%s [Y/n] ", question)
	line, err := bufio.NewReader(os.Stdin).ReadString('\n')
	if err != nil {
		fmt.Fprintln(os.Stderr)
		return false
	}
	answer := strings.ToLower(strings.TrimSpace(line))
	return answer == "" || strings.HasPrefix(answer, "y")
}

// describe tells apps apart by where they run and what runs them.
func describe(cwd string, a localapp.Listener) string {
	if real, err := filepath.EvalSymlinks(cwd); err == nil {
		cwd = real
	}
	dir, err := filepath.Rel(cwd, a.Dir)
	switch home, _ := os.UserHomeDir(); {
	case dir == ".":
		return a.Name()
	case err == nil && !strings.HasPrefix(dir, ".."):
	case home != "" && strings.HasPrefix(a.Dir, home+"/"):
		dir = "~" + strings.TrimPrefix(a.Dir, home)
	default:
		dir = a.Dir
	}
	return a.Name() + " in " + dir
}
