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

// findRunningApp is the app `beamd open` means when nobody said a port: the one
// running from this folder. It never guesses between several. Someone at a
// terminal picks one, and everyone else gets the commands to choose from.
//
// A link is public, so it also has to look like an app. Editors and coding agents
// run helpers in the project folder that answer on a random port.
func findRunningApp(cwd string, jsonOut bool) (localapp.Listener, error) {
	here, rest := localapp.Near(cwd)
	// A dev server can take a while to build its first page.
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	apps, pages := localapp.Websites(ctx, here)
	if !pages {
		apps = slices.DeleteFunc(apps, localapp.Listener.RandomPort)
	}
	switch {
	case len(apps) == 1:
		return apps[0], nil
	case len(apps) == 0 && len(here)+len(rest) == 0:
		return localapp.Listener{}, noAppHere(cwd)
	case len(apps) == 0:
		return localapp.Listener{}, fmt.Errorf("%w\n\nThese are running in the project too:\n\n%s", noAppHere(cwd), openCommands(cwd, slices.Concat(here, rest)))
	case jsonOut || !isWatched():
		return localapp.Listener{}, errors.New("beamd: several apps are running from this folder. Say which one:\n\n" + openCommands(cwd, apps))
	}
	return pickApp(cwd, apps)
}

func noAppHere(cwd string) error {
	start := self() + " run"
	if findPackage(cwd).startScript() == "" {
		start += " <command>"
	}
	return fmt.Errorf("beamd: no app is running from this folder. To start it and open its link:\n\n  %s\n\n"+
		"If it runs somewhere else, such as in a container, say which port it's on:\n\n  %s open 3000", start, self())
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

func pickApp(cwd string, apps []localapp.Listener) (localapp.Listener, error) {
	w := tabwriter.NewWriter(os.Stderr, 0, 0, 3, ' ', 0)
	_, _ = fmt.Fprintln(w, "Several apps are running from this folder:")
	for i, a := range apps {
		_, _ = fmt.Fprintf(w, "  %d\tport %d\t%s\n", i+1, a.Port, describe(cwd, a))
	}
	_ = w.Flush()
	in := bufio.NewReader(os.Stdin)
	for {
		fmt.Fprint(os.Stderr, "Which one? [1] ")
		line, err := in.ReadString('\n')
		if err != nil {
			return localapp.Listener{}, errors.New("")
		}
		line = strings.TrimSpace(line)
		if line == "" {
			return apps[0], nil
		}
		n, _ := strconv.Atoi(line)
		for i, a := range apps {
			if n == i+1 || n == a.Port {
				return a, nil
			}
		}
	}
}

// describe tells apps apart by where they run and what runs them.
func describe(cwd string, a localapp.Listener) string {
	if real, err := filepath.EvalSymlinks(cwd); err == nil {
		cwd = real
	}
	dir, err := filepath.Rel(cwd, a.Dir)
	if err != nil {
		dir = a.Dir
	}
	if dir == "." {
		return a.Name()
	}
	return a.Name() + " in " + dir
}
