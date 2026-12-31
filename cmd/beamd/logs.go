package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"net/url"
	"os"
	"os/signal"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/dynamismlabs/beamd/internal/beamdapi"
	"github.com/dynamismlabs/beamd/internal/client"
	"github.com/dynamismlabs/beamd/internal/daemon"
	"github.com/dynamismlabs/beamd/internal/naming"
)

// visitLine is a visit as a person reads it. name goes first when there is more
// than one link to tell apart.
func visitLine(v client.Visit, name string) string {
	return visitLineAt(v, name, time.TimeOnly)
}

func visitLineAt(v client.Visit, name, layout string) string {
	if name != "" {
		name = fmt.Sprintf("%-20s ", name)
	}
	return fmt.Sprintf("%s  %s%-6s %3d  %6s  %s", v.At.Local().Format(layout), name, v.Method, v.Status, duration(v.Millis), v.Path)
}

func duration(ms int64) string {
	if ms < 10_000 {
		return fmt.Sprintf("%dms", ms)
	}
	return fmt.Sprintf("%ds", ms/1000)
}

// logsCmd shows visits. For the links open on this computer it asks the
// processes that hold them, which each remember their last ones. Everything else
// comes from the website: other computers, closed links and earlier times. It
// never spawns an agent.
func logsCmd(args []string) {
	fs := flag.NewFlagSet("logs", flag.ExitOnError)
	follow := fs.Bool("follow", false, "keep printing visits as they come in")
	fs.BoolVar(follow, "f", false, "shorthand for --follow")
	all := fs.Bool("all", false, "visits to every link, also closed ones and those on other computers")
	sinceFlag := fs.String("since", "", "visits from this long ago, such as 30m, 6h or 2d, or from a day such as 2026-12-30")
	number := fs.Int("n", 0, "how many visits to show, up to 1000 (default: 50, or all that a link open here remembers)")
	jsonOut := fs.Bool("json", false, "print one JSON object per visit, one per line")
	cf := addClientFlags(fs)
	_ = fs.Parse(hoistFlags(args, clientFlagValueNames("since", "n")))
	if fs.NArg() > 1 || *number < 0 || *number > maxPastVisits {
		fmt.Fprintln(os.Stderr, "usage: beamd logs [name] [-f] [-n 50] [--since 2d] [--all] [--json]")
		os.Exit(2)
	}
	since, err := parseSince(*sinceFlag, time.Now())
	if err != nil {
		fmt.Fprintln(os.Stderr, "logs:", err)
		os.Exit(2)
	}
	name := naming.LabelFromText(fs.Arg(0))
	rc := resolveContext(cf)

	links := rc.openLinks()
	if name != "" {
		links = slices.DeleteFunc(links, func(it daemon.ListItem) bool { return it.Name != name })
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	show := func(visits []client.Visit, named bool) {
		layout := time.TimeOnly
		if len(visits) > 0 && !sameDay(visits[0].At, time.Now()) {
			layout = "Jan _2 " + time.TimeOnly
		}
		for _, v := range visits {
			switch {
			case *jsonOut:
				_ = json.NewEncoder(os.Stdout).Encode(v)
			case named:
				fmt.Println(visitLineAt(v, v.Name, layout))
			default:
				fmt.Println(visitLineAt(v, "", layout))
			}
		}
	}

	if past := *all || *sinceFlag != ""; past || (len(links) == 0 && !*follow) {
		s, err := rc.site("history of visits")
		switch {
		case err != nil && !past && name != "":
			fmt.Fprintf(os.Stderr, "no link named %q is open on this computer. `beamd list` shows what is\n", name)
			os.Exit(1)
		case err != nil && !past:
			fmt.Fprintln(os.Stderr, "no links are open on this computer")
			os.Exit(1)
		case err != nil:
			fmt.Fprintln(os.Stderr, "logs:", err)
			os.Exit(1)
		case !past && name == "" && !*jsonOut:
			fmt.Fprintln(os.Stderr, "beamd: no links are open on this computer, so this shows visits to all your links")
		}
		if err := pastVisits(ctx, s, name, since, *number, *follow, func(v []client.Visit) { show(v, name == "") }); err != nil {
			fmt.Fprintln(os.Stderr, "logs:", err)
			os.Exit(1)
		}
		return
	}

	seen := map[string]int{} // the last visit printed, per process
	first := true
	for {
		visits := newVisits(ctx, rc.AgentSocket, name, seen)
		if first && *number > 0 {
			visits = visits[max(0, len(visits)-*number):]
		}
		if first && len(visits) == 0 && !*jsonOut {
			fmt.Println("(no visits yet)")
		}
		show(visits, name == "" && len(links) > 1)
		first = false
		if !*follow {
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(500 * time.Millisecond):
		}
	}
}

const (
	fewVisits     = 50
	maxPastVisits = 1000 // what the website gives at once
	// lateVisits is how much later than its start the website can hear of a
	// visit: it comes in once the answer is complete.
	lateVisits = 2 * time.Minute
)

// pastVisits shows what the website has, oldest first, and with follow what comes
// in from then on.
func pastVisits(ctx context.Context, s *site, name string, since time.Time, number int, follow bool, show func([]client.Visit)) error {
	if number == 0 {
		number = fewVisits
		if !since.IsZero() {
			number = maxPastVisits // they asked for a time, so not for a number
		}
	}
	seen := map[string]bool{}
	var oldest time.Time // of the first ones, when there were more before them
	for first := true; ; first = false {
		// "parts" are what a page loads besides itself, which visits leave out.
		query := url.Values{"limit": {strconv.Itoa(number)}, "parts": {"false"}}
		if name != "" {
			query.Set("link", name)
		}
		if !since.IsZero() {
			query.Set("since", since.UTC().Format(time.RFC3339))
		}
		var past beamdapi.PastRequestList
		err := s.get(ctx, "/requests", query, &past)
		switch {
		case ctx.Err() != nil:
			return nil
		case err != nil && first:
			return err
		}
		var visits []client.Visit
		for _, r := range slices.Backward(past.Requests) {
			if v := visitFrom(r); !seen[r.Id] && !v.At.Before(oldest) {
				seen[r.Id] = true
				visits = append(visits, v)
				if follow && v.At.Add(-lateVisits).After(since) {
					since = v.At.Add(-lateVisits)
				}
			}
		}
		if first && len(visits) == 0 {
			fmt.Fprintln(os.Stderr, "(no visits yet)")
		}
		show(visits)
		if first && len(past.Requests) == number && len(visits) > 0 {
			oldest = visits[0].At
		}
		if first && len(past.Requests) == maxPastVisits && !follow {
			fmt.Fprintf(os.Stderr, "beamd: these are the last %d. There are more before them\n", maxPastVisits)
		}
		if !follow {
			return nil
		}
		number = maxPastVisits
		if since.IsZero() {
			since = time.Now().Add(-lateVisits)
		}
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(3 * time.Second):
		}
	}
}

func visitFrom(r beamdapi.PastRequest) client.Visit {
	v := client.Visit{Name: r.Link, Method: r.Method, Status: r.Status}
	v.At, _ = time.Parse(time.RFC3339, r.StartedAt)
	if r.Websocket {
		v.Method = "WS"
	}
	if r.Path != nil {
		v.Path = *r.Path
	}
	if r.TtfbMs != nil {
		v.Millis = int64(*r.TtfbMs)
	}
	return v
}

// parseSince reads "30m", "6h", "2d" and "2026-12-30". "" is the zero time.
func parseSince(s string, now time.Time) (time.Time, error) {
	if s == "" {
		return time.Time{}, nil
	}
	if days, ok := strings.CutSuffix(s, "d"); ok {
		if n, err := strconv.Atoi(days); err == nil && n > 0 {
			return now.AddDate(0, 0, -n), nil
		}
	}
	if d, err := time.ParseDuration(s); err == nil && d > 0 {
		return now.Add(-d), nil
	}
	if day, err := time.ParseInLocation(time.DateOnly, s, now.Location()); err == nil {
		return day, nil
	}
	return time.Time{}, fmt.Errorf("--since %q: use a time such as 30m, 6h or 2d, or a day such as 2026-12-30", s)
}

func sameDay(a, b time.Time) bool {
	return a.Local().Format(time.DateOnly) == b.Local().Format(time.DateOnly)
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
