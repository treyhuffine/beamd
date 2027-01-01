package e2e

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

const (
	low = "You've used 4.1 of your 5 GB of free data for December. When it runs out, your links close until January 1. " +
		"To get more, go to https://www.beamd.test/dashboard/billing or run `beamd plan`"
	out = "You've used your 5 GB of free data for December, so your links are closed until January 1. " +
		"To open them again now, go to https://www.beamd.test/dashboard/billing or run `beamd plan`"
)

func keyWith(fields string) string {
	return `{"kind":"key","slug":"acme","max_tunnels":25` + fields + `}`
}

// Someone whose data runs low hears about it where they work: on the next link,
// in the terminal of one that's open, and in what a coding agent reads.
func TestCLI_WarnsThatDataRunsLow(t *testing.T) {
	beamd, _ := buildBinaries(t)
	app := startWebApp(t, keyWith(""))
	edgeAddr := startHostedEdge(t, app)
	cfg, socket := writeCLIConfig(t, edgeAddr, "TOKEN")
	env := envWithHome(t.TempDir())
	port := strconv.Itoa(startDummyApp(t, "web"))
	lowJSON, _ := json.Marshal(low)

	watching := startCLI(t, env, beamd, "open", port, "--as", "fg", "--config", cfg)
	watching.waitFor("Your link is live")
	if _, stderr, code := runBeamd(t, env, beamd, "open", port, "--as", "bg", "-d", "--config", cfg); code != 0 || strings.Contains(stderr, "data") {
		t.Fatalf("open -d: exit %d, %s", code, stderr)
	}
	t.Cleanup(func() { stopAgent(socket) })

	app.answer(http.StatusOK, keyWith(`,"notice":`+string(lowJSON)))
	watching.waitFor("beamd: " + low + ".\n")
	var status string
	waitFor(t, "status to show the notice", func() bool {
		status, _, _ = runBeamd(t, env, beamd, "status", "--config", cfg)
		return strings.Contains(status, "notice:  "+low+".\n")
	})
	if got, _, _ := runBeamd(t, env, beamd, "status", "--json", "--config", cfg); !strings.Contains(got, `"notice":"You've used 4.1`) {
		t.Errorf("status --json: %s", got)
	}

	// Each open says it once, and the warning a person already saw isn't repeated
	// as the numbers go up.
	for _, args := range [][]string{{"open", port, "-d"}, {"open", port, "-d", "--json"}} {
		stdout, stderr, code := runBeamd(t, env, beamd, append(args, "--as", "more", "--config", cfg)...)
		if code != 0 {
			t.Fatalf("%v: %s", args, stderr)
		}
		if args[len(args)-1] == "--json" {
			var opened struct{ Notice string }
			if err := json.Unmarshal([]byte(stdout), &opened); err != nil || opened.Notice != low {
				t.Errorf("%v: %v, notice %q", args, err, opened.Notice)
			}
			continue
		}
		if strings.Count(stderr, "beamd: "+low) != 1 {
			t.Errorf("%v said:\n%s", args, stderr)
		}
	}
	app.answer(http.StatusOK, keyWith(`,"notice":"You've used 4.9 of it"`))
	app.waitForChecks(t, 8)
	if got := watching.output(); strings.Count(got, "of your 5 GB") != 1 || strings.Contains(got, "4.9") {
		t.Errorf("repeated the warning:\n%s", got)
	}

	// A new link prints it under its address.
	next := startCLI(t, env, beamd, "open", port, "--as", "next", "--config", cfg)
	next.waitFor("You've used 4.9 of it")
	if got := next.output(); strings.Index(got, "Your link is live") > strings.Index(got, "You've used 4.9") {
		t.Errorf("the notice came before the link:\n%s", got)
	}
}

func TestCLI_ExplainsThatDataRanOut(t *testing.T) {
	beamd, _ := buildBinaries(t)
	app := startWebApp(t, keyWith(""))
	edgeAddr := startHostedEdge(t, app)
	cfg, socket := writeCLIConfig(t, edgeAddr, "TOKEN")
	env := envWithHome(t.TempDir())
	port := strconv.Itoa(startDummyApp(t, "web"))
	reason, _ := json.Marshal(out)
	ranOut := `{"slug":"","refused":[{"slug":"acme","reason":` + string(reason) + `}]}`

	watching := startCLI(t, env, beamd, "open", port, "--as", "fg", "--config", cfg)
	watching.waitFor("Your link is live")
	app.answer(http.StatusOK, ranOut)
	watching.waitFor("beamd: tunnel offline. " + out + ".\n")

	// Every way to open a link says just that, without the machinery around it.
	t.Cleanup(func() { stopAgent(socket) })
	refuses := func(name string, args ...string) {
		t.Helper()
		stdout, stderr, code := runBeamd(t, env, beamd, append([]string{args[0], "--config", cfg, "--as", "more"}, args[1:]...)...)
		if code == 0 || stdout != "" {
			t.Errorf("%s: exit %d, printed %q", name, code, stdout)
		}
		if said := strings.TrimSpace(stderr); !strings.HasSuffix(strings.TrimSuffix(said, "."), out) || strings.Count(said, "\n") > 0 || len(said) > len(out)+20 {
			t.Errorf("%s said:\n%s", name, stderr)
		}
	}
	refuses("open", "open", port)
	refuses("open -d", "open", port, "-d")
	refuses("run", "run", "--port", port, "--", "sleep", "5")

	// A link in the background is cut off, and the list says why.
	app.answer(http.StatusOK, keyWith(""))
	waitFor(t, "a link in the background", func() bool {
		_, _, code := runBeamd(t, env, beamd, "open", port, "--as", "bg", "-d", "--config", cfg)
		return code == 0
	})
	if _, stderr, _ := runBeamd(t, env, beamd, "list", "--config", cfg); stderr != "" {
		t.Errorf("list, with all well, said:\n%s", stderr)
	}
	app.answer(http.StatusOK, ranOut)
	waitFor(t, "the list to say why", func() bool {
		stdout, stderr, _ := runBeamd(t, env, beamd, "list", "--config", cfg)
		return strings.Contains(stdout, "unhealthy") && stderr == "beamd: "+out+".\n"
	})
	refuses("open -d, with an agent", "open", port, "-d")
}

// fakeSite stands in for the website's API.
type fakeSite struct {
	mu       sync.Mutex
	answers  map[string]string // "GET /plan" → its JSON
	status   int
	requests []string // "GET /plan?workspace=acme {body}"
}

func (s *fakeSite) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	path := strings.TrimPrefix(r.URL.Path, "/api/v1")
	var body json.RawMessage
	_ = json.NewDecoder(r.Body).Decode(&body)
	s.requests = append(s.requests, strings.TrimSpace(fmt.Sprintf("%s %s?%s %s", r.Method, path, r.URL.RawQuery, body)))
	if r.Header.Get("Authorization") != "Bearer TOKEN" {
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	if s.status != 0 {
		w.WriteHeader(s.status)
	}
	_, _ = w.Write([]byte(s.answers[r.Method+" "+path]))
}

func (s *fakeSite) set(status int, call, answer string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.status, s.answers[call] = status, answer
}

func (s *fakeSite) last() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.requests[len(s.requests)-1]
}

func (s *fakeSite) count() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.requests)
}

func planJSON(plan, name string, usedMB, includedGB int, more string) string {
	return fmt.Sprintf(`{"workspace":"acme","plan":%q,"name":%q,
		"periodStart":"2026-12-01T00:00:00.000Z","periodEnd":"2027-01-01T00:00:00.000Z",
		"requests":10342,"totalBytes":%d,"includedBytes":%d,
		"perExtraGBCents":null,"extraCents":0,"paused":false,"notice":null,"canChange":true,
		"links":[{"name":"web","requests":8412,"totalBytes":2900000000},{"name":"api","requests":1,"totalBytes":812345678}],
		"plans":[
		 {"id":"basic","name":"Basic","includes":["50 GB of data a month"],"monthlyCents":1000,"annualCents":9600,"perExtraGBCents":10},
		 {"id":"pro","name":"Pro","includes":["200 GB of data a month"],"monthlyCents":2000,"annualCents":19200,"perExtraGBCents":8}],
		"billingUrl":"https://www.beamd.test/dashboard/billing"%s}`,
		plan, name, usedMB*1_000_000, includedGB*1_000_000_000, more)
}

func startSite(t *testing.T) (site *fakeSite, env []string, cfg, edgeAddr string) {
	t.Helper()
	site = &fakeSite{answers: map[string]string{"GET /plan": planJSON("free", "Free", 3712, 5, "")}}
	app := startWebApp(t, keyWith(""))
	app.site = site
	edgeAddr = startHostedEdge(t, app)
	cfg, _ = writeCLIConfig(t, edgeAddr, "TOKEN")
	return site, envWithHome(t.TempDir()), cfg, edgeAddr
}

func TestCLI_Usage(t *testing.T) {
	beamd, _ := buildBinaries(t)
	site, env, cfg, _ := startSite(t)
	usage := func(args ...string) (string, string, int) {
		return runBeamd(t, env, beamd, append([]string{"usage", "--config", cfg}, args...)...)
	}

	got, stderr, code := usage("--scope", "acme")
	if want := `Free plan: 3.7 of 5 GB used in December. Starts over on Jan 1.

  web     2.9 GB  8,412 requests
  api     812 MB      1 request

Need more? Run ` + "`beamd plan`, or go to https://www.beamd.test/dashboard/billing\n"; code != 0 || got != want {
		t.Errorf("exit %d, %s\n%s\nwant:\n%s", code, stderr, got, want)
	}
	if got := site.last(); got != "GET /plan?workspace=acme" {
		t.Errorf("asked %q", got)
	}

	notice, _ := json.Marshal(out)
	site.set(0, "GET /plan", planJSON("free", "Free", 5001, 5, `,"paused":true,"notice":`+string(notice)))
	if got, _, _ := usage(); !strings.HasPrefix(got, "Free plan: 5 of 5 GB used") || !strings.HasSuffix(got, "\n\n"+out+".\n") {
		t.Errorf("ran out:\n%s", got)
	}

	site.set(0, "GET /plan", planJSON("basic", "Basic", 53000, 50, `,"perExtraGBCents":10,"extraCents":30`))
	if got, _, _ := usage(); !strings.HasPrefix(got, "Basic plan: 53 of 50 GB used in December. Starts over on Jan 1.\nExtra data: 3.0 GB at $0.10 per GB, $0.30 so far.\n") || strings.Contains(got, "Need more") {
		t.Errorf("paid plan:\n%s", got)
	}

	var parsed struct {
		TotalBytes int
		Links      []struct{ Name string }
	}
	if got, _, _ := usage("--json"); json.Unmarshal([]byte(got), &parsed) != nil || parsed.TotalBytes != 53_000_000_000 || len(parsed.Links) != 2 {
		t.Errorf("--json: %s", got)
	}

	// The site's own words for what's wrong.
	site.set(http.StatusForbidden, "GET /plan", `{"error":"forbidden","message":"No access to that workspace"}`)
	if got, stderr, code := usage(); code != 1 || got != "" || stderr != "beamd: No access to that workspace.\n" {
		t.Errorf("refused: exit %d, %q, %q", code, got, stderr)
	}
}

func TestCLI_Plan(t *testing.T) {
	beamd, _ := buildBinaries(t)
	site, env, cfg, _ := startSite(t)
	site.set(0, "POST /plan/checkout", `{"url":"https://checkout.stripe.test/pay"}`)
	site.set(0, "POST /plan/portal", `{"url":"https://billing.stripe.test/portal"}`)
	plan := func(args ...string) (string, string, int) {
		return runBeamd(t, env, beamd, append([]string{"plan", "--config", cfg}, args...)...)
	}

	got, stderr, code := plan()
	if want := `acme is on Free: 3.7 of 5 GB used in December.

  Basic   $10 a month, or $96 a year
          50 GB of data a month

  Pro     $20 a month, or $192 a year
          200 GB of data a month

To choose one, run ` + "`beamd plan basic` or `beamd plan pro`. You pay on Stripe's page.\nOr choose on the website: https://www.beamd.test/dashboard/billing\n"; code != 0 || got != want {
		t.Errorf("exit %d, %s\n%s\nwant:\n%s", code, stderr, got, want)
	}

	// A script or a coding agent gets the link, and isn't kept waiting.
	got, _, code = plan("basic")
	if want := `Basic for acme is $10 a month. Add --yearly to pay $96 a year instead.
Pay on Stripe's page. Nothing is charged before that:

  https://checkout.stripe.test/pay
`; code != 0 || got != want {
		t.Errorf("exit %d\n%s\nwant:\n%s", code, got, want)
	}
	if got := site.last(); got != `POST /plan/checkout? {"interval":"monthly","plan":"basic"}` {
		t.Errorf("asked %q", got)
	}
	if got, _, _ := plan("Pro", "--yearly"); !strings.HasPrefix(got, "Pro for acme is $192 a year.\n") {
		t.Errorf("yearly:\n%s", got)
	}
	if got := site.last(); got != `POST /plan/checkout? {"interval":"annual","plan":"pro"}` {
		t.Errorf("asked %q", got)
	}
	if got, _, _ := plan("basic", "--json"); got != `{"url":"https://checkout.stripe.test/pay"}`+"\n" {
		t.Errorf("--json: %q", got)
	}
	if _, stderr, code := plan("gold"); code != 2 || !strings.Contains(stderr, `no plan named "gold". Choose basic or pro`) {
		t.Errorf("unknown plan: exit %d, %q", code, stderr)
	}
	if _, stderr, code := plan("--manage"); code != 1 || !strings.Contains(stderr, "nothing to manage") {
		t.Errorf("manage Free: exit %d, %q", code, stderr)
	}

	// Someone who already pays goes to the page that changes their subscription,
	// never to one that would start a second.
	site.set(0, "GET /plan", planJSON("basic", "Basic", 100, 50, `,"perExtraGBCents":10`))
	for _, args := range [][]string{{"pro"}, {"--manage"}} {
		if got, _, code := plan(args...); code != 0 || !strings.Contains(got, "https://billing.stripe.test/portal") {
			t.Errorf("%v: exit %d\n%s", args, code, got)
		}
		if got := site.last(); !strings.HasPrefix(got, "POST /plan/portal") {
			t.Errorf("%v asked %q", args, got)
		}
	}
	if got, _, code := plan("basic"); code != 0 || got != "acme is already on Basic\n" {
		t.Errorf("same plan: exit %d, %q", code, got)
	}
	if got, _, _ := plan(); !strings.Contains(got, "0.1 of 50 GB used in December. Extra data is $0.10 per GB.") || !strings.Contains(got, "beamd plan --manage") || strings.Contains(got, "$20") {
		t.Errorf("on a paid plan:\n%s", got)
	}

	// Not an owner, or an API key.
	site.set(0, "GET /plan", planJSON("free", "Free", 100, 5, `,"canChange":false`))
	if got, _, _ := plan(); !strings.HasSuffix(got, "\nAn owner of acme can change the plan at https://www.beamd.test/dashboard/billing\n") {
		t.Errorf("not an owner:\n%s", got)
	}
}

// A server of your own has no website behind it, and says so.
func TestCLI_PlanCommandsNeedTheWebsite(t *testing.T) {
	beamd, _ := buildBinaries(t)
	_, edgeAddr := startEdge(t, map[string]string{"TOKEN": "me"})
	cfg, _ := writeCLIConfig(t, edgeAddr, "TOKEN")
	env := envWithHome(t.TempDir())
	for _, args := range [][]string{{"usage"}, {"plan"}, {"list", "--all"}, {"logs", "--all"}} {
		_, stderr, code := runBeamd(t, env, beamd, append(args, "--config", cfg)...)
		if code != 1 || !strings.Contains(stderr, "runs on its own, without the Beamd website") {
			t.Errorf("%v: exit %d, %q", args, code, stderr)
		}
	}
	if _, stderr, code := runBeamd(t, env, beamd, "logs", "--config", cfg); code != 1 || stderr != "no links are open on this computer\n" {
		t.Errorf("logs: exit %d, %q", code, stderr)
	}
	home := filepath.Join(t.TempDir(), "nobody")
	if err := os.Mkdir(home, 0o700); err != nil {
		t.Fatal(err)
	}
	if _, stderr, code := runBeamd(t, envWithHome(home), beamd, "usage"); code != 2 || !strings.Contains(stderr, "not logged in") {
		t.Errorf("without a login: exit %d, %q", code, stderr)
	}
}

func TestCLI_LinksAndVisitsOfEveryComputer(t *testing.T) {
	beamd, _ := buildBinaries(t)
	site, env, cfg, edgeAddr := startSite(t)
	port := strconv.Itoa(startDummyApp(t, "web"))
	here := startCLI(t, env, beamd, "open", port, "--as", "web", "--config", cfg)
	here.waitFor("Your link is live")
	site.set(0, "GET /links", `{"links":[{"name":"docs","url":"https://docs.acme.`+testBaseDomain+`"},{"name":"web","url":"https://web.acme.`+testBaseDomain+`"}]}`)

	list, stderr, code := runBeamd(t, env, beamd, "list", "--all", "--config", cfg)
	lines := strings.Split(strings.TrimSpace(list), "\n")
	if code != 0 || len(lines) != 2 || !strings.Contains(lines[0], ":"+port) || !strings.Contains(lines[0], "(in a terminal)") ||
		!strings.HasPrefix(lines[1], "docs ") || !strings.HasSuffix(lines[1], "https://docs.acme."+testBaseDomain+"  (another computer)") {
		t.Errorf("list --all: exit %d, %s\n%s", code, stderr, list)
	}
	if strings.Index(lines[0], "https://") != strings.Index(lines[1], "https://") {
		t.Errorf("columns don't line up:\n%s", list)
	}
	var items []map[string]any
	if got, _, _ := runBeamd(t, env, beamd, "list", "--all", "--json", "--config", cfg); json.Unmarshal([]byte(got), &items) != nil ||
		len(items) != 2 || items[0]["elsewhere"] != nil || items[1]["elsewhere"] != true || items[1]["name"] != "docs" {
		t.Errorf("list --all --json: %s", got)
	}
	if got, _, _ := runBeamd(t, env, beamd, "list", "--config", cfg); strings.Contains(got, "docs") {
		t.Errorf("list without --all:\n%s", got)
	}

	hc := publicHTTPSClient(edgeAddr, "web.acme."+testBaseDomain)
	checkResponse(t, hc, "https://web.acme."+testBaseDomain+"/here", "web: GET /here\n")

	now := time.Now().UTC()
	visit := func(id string, at time.Time, link, path string, more string) string {
		return fmt.Sprintf(`{"id":%q,"startedAt":%q,"link":%q,"host":"h","method":"GET","path":%s,"status":200,"outcome":"ok","websocket":false,"ttfbMs":12,"bytesIn":0,"bytesOut":1%s}`,
			id, at.Format("2006-01-02T15:04:05.000Z"), link, path, more)
	}
	site.set(0, "GET /requests", `{"requests":[`+strings.Join([]string{
		visit("3", now, "docs", `"/new"`, ""),
		visit("2", now.Add(-time.Second), "docs", "null", `,"websocket":true,"ttfbMs":null`),
		visit("1", now.Add(-48*time.Hour), "old", `"/first"`, ""),
	}, ",")+`]}`)
	logs := func(args ...string) (string, string, int) {
		return runBeamd(t, env, beamd, append([]string{"logs", "--config", cfg}, args...)...)
	}

	// Links open here answer for themselves, without the website.
	asked := site.count()
	if got, _, _ := logs(); !strings.Contains(got, "/here") || strings.Contains(got, "/new") {
		t.Errorf("logs:\n%s", got)
	}
	if site.count() != asked {
		t.Errorf("asked the website %q for a link that's open here", site.last())
	}

	got, stderr, code := logs("--all")
	lines = strings.Split(strings.TrimSpace(got), "\n")
	if code != 0 || len(lines) != 3 ||
		!regexp.MustCompile(`^\w{3} [ \d]\d \d\d:\d\d:\d\d  old +GET +200 +12ms  /first$`).MatchString(lines[0]) ||
		!strings.Contains(lines[1], " WS ") || !strings.HasSuffix(lines[2], "/new") {
		t.Errorf("logs --all: exit %d, %s\n%s", code, stderr, got)
	}
	if got := site.last(); got != "GET /requests?limit=50&parts=false" {
		t.Errorf("asked %q", got)
	}

	// One that isn't open here, a time and a number.
	if _, _, code := logs("docs"); code != 0 || site.last() != "GET /requests?limit=50&link=docs&parts=false" {
		t.Errorf("logs docs: exit %d, asked %q", code, site.last())
	}
	if _, _, code := logs("web", "--since", "2026-12-30", "-n", "7"); code != 0 || !strings.HasPrefix(site.last(), "GET /requests?limit=7&link=web&parts=false&since=2026-12-") {
		t.Errorf("logs --since -n: exit %d, asked %q", code, site.last())
	}
	if _, stderr, code := logs("--since", "yesterday"); code != 2 || !strings.Contains(stderr, "30m, 6h or 2d") {
		t.Errorf("logs --since yesterday: exit %d, %q", code, stderr)
	}
	var first struct {
		At, Name, Method, Path string
		Status, Ms             int
	}
	got, _, _ = logs("--all", "--json")
	if err := json.Unmarshal([]byte(strings.SplitN(got, "\n", 2)[0]), &first); err != nil || first.Name != "old" || first.Path != "/first" || first.Ms != 12 || first.At == "" {
		t.Errorf("logs --all --json: %v\n%s", err, got)
	}

	// Following shows each visit once, whenever it comes in.
	following := startCLI(t, env, beamd, "logs", "--all", "-f", "--config", cfg)
	following.waitFor("/new")
	site.set(0, "GET /requests", `{"requests":[`+visit("4", now.Add(time.Second), "docs", `"/later"`, "")+","+visit("3", now, "docs", `"/new"`, "")+`]}`)
	following.waitFor("/later")
	if got := following.output(); strings.Count(got, "/new") != 1 {
		t.Errorf("repeated a visit:\n%s", got)
	}
}
