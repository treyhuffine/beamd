package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/dynamismlabs/beamd/internal/beamdapi"
	"github.com/dynamismlabs/beamd/internal/daemon"
)

// usageCmd shows what this month used of the plan, and which links used it.
func usageCmd(args []string) {
	fs := flag.NewFlagSet("usage", flag.ExitOnError)
	jsonOut := fs.Bool("json", false, "print a JSON object and nothing else")
	cf := addClientFlags(fs)
	_ = fs.Parse(hoistFlags(args, clientFlagValueNames()))
	if fs.NArg() > 0 {
		fmt.Fprintln(os.Stderr, "usage: beamd usage [--json]")
		os.Exit(2)
	}
	rc := resolveContext(cf)
	plan := mustPlan(rc.mustSite("plan"))
	if *jsonOut {
		_ = json.NewEncoder(os.Stdout).Encode(plan)
		return
	}
	who := ""
	if rc.Account != nil && len(rc.Account.Scopes) > 1 {
		who = plan.Workspace + ", "
	}
	fmt.Print(who + usageReport(plan))
}

// maxLinksShown keeps the report on one screen. --json has every link.
const maxLinksShown = 15

func usageReport(p *beamdapi.PlanStatus) string {
	var b strings.Builder
	start, end := monthOf(p)
	fmt.Fprintf(&b, "%s plan: %s used in %s. Starts over on %s.\n",
		p.Name, ofAllowance(p), start.Format("January"), end.Format("Jan 2"))
	if p.PerExtraGBCents != nil && p.TotalBytes > p.IncludedBytes {
		fmt.Fprintf(&b, "Extra data: %s at %s per GB, %s so far.\n",
			dataSize(p.TotalBytes-p.IncludedBytes), dollars(*p.PerExtraGBCents), dollars(p.ExtraCents))
	}

	if len(p.Links) > 0 {
		b.WriteString("\n")
	}
	shown := p.Links[:min(len(p.Links), maxLinksShown)]
	name, number := 0, 0
	for _, l := range shown {
		name, number = max(name, len(l.Name)), max(number, len(grouped(l.Requests)))
	}
	for _, l := range shown {
		requests := counted(l.Requests, "request")
		pad := number - len(grouped(l.Requests)) // so the numbers line up
		fmt.Fprintf(&b, "  %-*s  %9s  %*s%s\n", name, l.Name, dataSize(l.TotalBytes), pad, "", requests)
	}
	if more := len(p.Links) - len(shown); more > 0 {
		fmt.Fprintf(&b, "  and %s that used less\n", counted(more, "link"))
	}

	switch {
	case p.Notice != nil:
		fmt.Fprintf(&b, "\n%s\n", sentence(*p.Notice))
	case p.Plan == "free":
		fmt.Fprintf(&b, "\nNeed more? Run `%s plan`, or go to %s\n", self(), p.BillingUrl)
	}
	return b.String()
}

// planCmd shows the plans, and takes someone to Stripe's page to pay for one or
// to manage the one they have. Nothing is ever charged from here.
func planCmd(args []string) {
	fs := flag.NewFlagSet("plan", flag.ExitOnError)
	yearly := fs.Bool("yearly", false, "pay once a year, which costs less")
	manage := fs.Bool("manage", false, "change or cancel your plan, update your card or see invoices, on Stripe's page")
	jsonOut := fs.Bool("json", false, "print a JSON object and nothing else")
	cf := addClientFlags(fs)
	_ = fs.Parse(hoistFlags(args, clientFlagValueNames()))
	if fs.NArg() > 1 || (*manage && fs.NArg() > 0) || (*yearly && fs.NArg() == 0) {
		fmt.Fprintln(os.Stderr, "usage: beamd plan [name [--yearly]] [--json]\n       beamd plan --manage [--json]")
		os.Exit(2)
	}
	rc := resolveContext(cf)
	s := rc.mustSite("plans")
	plan := mustPlan(s)

	want := strings.ToLower(fs.Arg(0))
	if want == "" && !*manage {
		if *jsonOut {
			_ = json.NewEncoder(os.Stdout).Encode(plan)
			return
		}
		fmt.Print(planReport(plan))
		return
	}

	i := slices.IndexFunc(plan.Plans, func(o beamdapi.PlanOffer) bool { return o.Id == want })
	switch {
	case *manage && plan.Plan == "free":
		fmt.Fprintf(os.Stderr, "You're on Free, so there's nothing to manage. `%s plan` shows the others\n", self())
		os.Exit(1)
	case *manage:
	case want == plan.Plan:
		fmt.Printf("%s is already on %s\n", plan.Workspace, plan.Name)
		return
	case want == "free":
		fmt.Fprintf(os.Stderr, "To go back to Free, cancel %s with `%s plan --manage`\n", plan.Name, self())
		os.Exit(2)
	case i < 0:
		var names []string
		for _, o := range plan.Plans {
			names = append(names, o.Id)
		}
		fmt.Fprintf(os.Stderr, "there's no plan named %q. Choose %s\n", want, strings.Join(names, " or "))
		os.Exit(2)
	}

	var page beamdapi.StripePage
	var err error
	var intro string
	switch {
	case *manage:
		intro = "Change or cancel your plan, update your card and see invoices on Stripe's page:"
		err = s.post(context.Background(), "/plan/portal", nil, &page)
	case plan.Plan != "free":
		// It has a subscription already. A second one would charge twice.
		intro = fmt.Sprintf("Switch from %s to %s on Stripe's page:", plan.Name, plan.Plans[i].Name)
		err = s.post(context.Background(), "/plan/portal", nil, &page)
	default:
		interval, price := "monthly", dollars(plan.Plans[i].MonthlyCents)+" a month"
		other := fmt.Sprintf(" Add --yearly to pay %s a year instead.", dollars(plan.Plans[i].AnnualCents))
		if *yearly {
			interval, price, other = "annual", dollars(plan.Plans[i].AnnualCents)+" a year", ""
		}
		intro = fmt.Sprintf("%s for %s is %s.%s\nPay on Stripe's page. Nothing is charged before that:", plan.Plans[i].Name, plan.Workspace, price, other)
		err = s.post(context.Background(), "/plan/checkout", map[string]string{"plan": want, "interval": interval}, &page)
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "beamd: %s\n", sentence(err.Error()))
		if !plan.CanChange {
			fmt.Fprintf(os.Stderr, "An owner of %s can do it at %s\n", plan.Workspace, plan.BillingUrl)
		}
		os.Exit(1)
	}
	if *jsonOut {
		_ = json.NewEncoder(os.Stdout).Encode(page)
		return
	}
	fmt.Printf("%s\n\n  %s\n", intro, page.Url)
	if !isWatched() {
		return // a script or a coding agent, which passes the link on
	}
	if openBrowser(page.Url) {
		fmt.Println("\nIt should be open in your browser now.")
	}
	if !*manage {
		waitForPlan(rc, s, plan, want)
	}
}

// waitForPlan stays until the payment went through, so the person who made it
// sees that it worked.
func waitForPlan(rc *tunnelContext, s *site, before *beamdapi.PlanStatus, want string) {
	fmt.Println("\nWaiting for it to go through. Press Ctrl-C to stop waiting. That doesn't cancel anything.")
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	ctx, cancel := context.WithTimeout(ctx, time.Hour) // as long as Stripe keeps the page
	defer cancel()
	for {
		select {
		case <-ctx.Done():
			fmt.Printf("\n`%s plan` shows which plan you're on\n", self())
			return
		case <-time.After(3 * time.Second):
		}
		var now beamdapi.PlanStatus
		if s.get(ctx, "/plan", nil, &now) != nil || now.Plan != want {
			continue
		}
		fmt.Printf("\n%s is on %s now, with %d GB of data a month. Thank you!\n", now.Workspace, now.Name, now.IncludedBytes/gigabyte)
		if before.Paused {
			daemon.RetryAll(ctx, rc.AgentSocket)
			fmt.Println("Your links on this computer are coming back now. On other computers it can take 5 minutes.")
		}
		return
	}
}

func planReport(p *beamdapi.PlanStatus) string {
	var b strings.Builder
	start, _ := monthOf(p)
	extra := ""
	if p.PerExtraGBCents != nil {
		extra = fmt.Sprintf(" Extra data is %s per GB.", dollars(*p.PerExtraGBCents))
	}
	fmt.Fprintf(&b, "%s is on %s: %s used in %s.%s\n", p.Workspace, p.Name, ofAllowance(p), start.Format("January"), extra)
	if p.Paused {
		fmt.Fprintf(&b, "%s\n", sentence(*p.Notice))
	}
	if p.Plan == "free" {
		for _, o := range p.Plans {
			fmt.Fprintf(&b, "\n  %-7s %s a month, or %s a year\n", o.Name, dollars(o.MonthlyCents), dollars(o.AnnualCents))
			for _, line := range o.Includes {
				fmt.Fprintf(&b, "          %s\n", line)
			}
		}
	}
	b.WriteString("\n")
	switch {
	case !p.CanChange:
		fmt.Fprintf(&b, "An owner of %s can change the plan at %s\n", p.Workspace, p.BillingUrl)
	case p.Plan == "free":
		var commands []string
		for _, o := range p.Plans {
			commands = append(commands, fmt.Sprintf("`%s plan %s`", self(), o.Id))
		}
		fmt.Fprintf(&b, "To choose one, run %s. You pay on Stripe's page.\nOr choose on the website: %s\n", strings.Join(commands, " or "), p.BillingUrl)
	default:
		fmt.Fprintf(&b, "To change or cancel it, update your card or see invoices, run `%s plan --manage`\n", self())
	}
	return b.String()
}

func mustPlan(s *site) *beamdapi.PlanStatus {
	var p beamdapi.PlanStatus
	if err := s.get(context.Background(), "/plan", nil, &p); err != nil {
		fmt.Fprintf(os.Stderr, "beamd: %s\n", sentence(err.Error()))
		os.Exit(1)
	}
	return &p
}

// gigabyte is decimal, like the plans.
const gigabyte = 1_000_000_000

// monthOf is the month a plan counts data for. It starts and ends at midnight UTC.
func monthOf(p *beamdapi.PlanStatus) (start, end time.Time) {
	start, _ = time.Parse(time.RFC3339, p.PeriodStart)
	end, _ = time.Parse(time.RFC3339, p.PeriodEnd)
	return start.UTC(), end.UTC()
}

// ofAllowance is "3.7 of 5 GB". It rounds down, so it says 5 of 5 only when
// nothing is left.
func ofAllowance(p *beamdapi.PlanStatus) string {
	used := "under 0.1"
	if tenths := p.TotalBytes / (gigabyte / 10); tenths > 0 || p.TotalBytes == 0 {
		used = strings.TrimSuffix(fmt.Sprintf("%d.%d", tenths/10, tenths%10), ".0")
	}
	return fmt.Sprintf("%s of %d GB", used, p.IncludedBytes/gigabyte)
}

func dataSize(bytes int) string {
	switch {
	case bytes >= gigabyte:
		return fmt.Sprintf("%.1f GB", float64(bytes)/gigabyte)
	case bytes >= 1_000_000:
		return fmt.Sprintf("%d MB", bytes/1_000_000)
	case bytes >= 1_000:
		return fmt.Sprintf("%d KB", bytes/1_000)
	}
	return fmt.Sprintf("%d B", bytes)
}

// dollars writes cents as "$10" or "$0.10".
func dollars(cents int) string {
	if cents%100 == 0 {
		return "$" + grouped(cents/100)
	}
	return fmt.Sprintf("$%s.%02d", grouped(cents/100), cents%100)
}

// counted is "1 request" or "8,412 requests".
func counted(n int, what string) string {
	if n != 1 {
		what += "s"
	}
	return grouped(n) + " " + what
}

func grouped(n int) string {
	s := strconv.Itoa(n)
	for i := len(s) - 3; i > 0; i -= 3 {
		s = s[:i] + "," + s[i:]
	}
	return s
}
