package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"slices"
	"syscall"
	"time"

	"github.com/dynamismlabs/beamd/internal/client"
	"github.com/dynamismlabs/beamd/internal/daemon"
	"github.com/dynamismlabs/beamd/internal/naming"
)

// visitLine is a visit as a person reads it. name goes first when there is more
// than one link to tell apart.
func visitLine(v client.Visit, name string) string {
	if name != "" {
		name = fmt.Sprintf("%-20s ", name)
	}
	return fmt.Sprintf("%s  %s%-6s %3d  %6s  %s", v.At.Local().Format(time.TimeOnly), name, v.Method, v.Status, duration(v.Millis), v.Path)
}

func duration(ms int64) string {
	if ms < 10_000 {
		return fmt.Sprintf("%dms", ms)
	}
	return fmt.Sprintf("%ds", ms/1000)
}

// logsCmd shows the last visits to the links open on this computer, in the
// background or in another terminal. Each process remembers its own. It never
// spawns an agent.
func logsCmd(args []string) {
	fs := flag.NewFlagSet("logs", flag.ExitOnError)
	follow := fs.Bool("follow", false, "keep printing visits as they come in")
	fs.BoolVar(follow, "f", false, "shorthand for --follow")
	jsonOut := fs.Bool("json", false, "print one JSON object per visit, one per line")
	cf := addClientFlags(fs)
	_ = fs.Parse(hoistFlags(args, clientFlagValueNames()))
	if fs.NArg() > 1 {
		fmt.Fprintln(os.Stderr, "usage: beamd logs [name] [-f] [--json]")
		os.Exit(2)
	}
	name := naming.LabelFromText(fs.Arg(0))
	rc := resolveContext(cf)

	links := rc.openLinks()
	if name != "" {
		links = slices.DeleteFunc(links, func(it daemon.ListItem) bool { return it.Name != name })
	}
	if len(links) == 0 && !*follow {
		if name != "" {
			fmt.Fprintf(os.Stderr, "no link named %q is open on this computer. `beamd list` shows what is\n", name)
		} else {
			fmt.Fprintln(os.Stderr, "no links are open on this computer")
		}
		os.Exit(1)
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	seen := map[string]int{} // the last visit printed, per process
	count := 0
	for {
		visits := newVisits(ctx, rc.AgentSocket, name, seen)
		count += len(visits)
		for _, v := range visits {
			if *jsonOut {
				_ = json.NewEncoder(os.Stdout).Encode(v)
				continue
			}
			label := ""
			if name == "" && len(links) > 1 {
				label = v.Name
			}
			fmt.Println(visitLine(v, label))
		}
		if !*follow {
			break
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(500 * time.Millisecond):
		}
	}
	if count == 0 && !*jsonOut {
		fmt.Println("(no visits yet)")
	}
}

// newVisits asks every process that holds links for the visits since the last
// time, oldest first.
func newVisits(ctx context.Context, agentSocket, name string, seen map[string]int) []client.Visit {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	var all []client.Visit
	for _, socket := range daemon.OpenSockets(ctx, agentSocket) {
		visits, err := daemon.NewLocalClient(socket).Visits(ctx, seen[socket])
		if errors.Is(err, daemon.ErrNoVisits) && seen[socket] == 0 {
			fmt.Fprintln(os.Stderr, "beamd: some links are held by an older version that doesn't keep visits. `beamd reload` updates the ones in the background")
			seen[socket] = -1
		}
		for _, v := range visits {
			seen[socket] = v.Seq
			if name == "" || v.Name == name {
				all = append(all, v.Visit)
			}
		}
	}
	slices.SortStableFunc(all, func(a, b client.Visit) int { return a.At.Compare(b.At) })
	return all
}
