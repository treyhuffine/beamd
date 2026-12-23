// edgeload load-tests an edge started by test/perf/edgehost. It plays every
// other part itself: the web app that checks credentials, the clients and the
// apps behind them, and the visitors. scripts/perf-edge.sh runs the full set.
//
// Never point it at a shared or production edge: it exhausts every limit.
package main

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"math"
	"math/rand/v2"
	"net"
	"net/http"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/dynamismlabs/beamd/internal/client"
)

const baseDomain = "perf.test"

var (
	control    = flag.String("control", "http://10.77.0.2:9900", "edgehost address")
	edgeAddr   = flag.String("edge", "10.77.0.2:443", "edge address")
	selfAddr   = flag.String("self", "10.77.0.1:9800", "where the edge finds the fake web app; also its listen address")
	edgeBinary = flag.String("binary", "beamd-new", "edge binary, in edgehost's directory")
	config     = flag.String("config", "", "extra beamd.yaml lines, separated by ;")
	env        = flag.String("env", "", "extra edge environment, separated by ,")
	scenario   = flag.String("scenario", "idle", "idle, noisy, burst, download, upload, slow, storm or limits")
	transport  = flag.String("transport", "tcp", "tcp or quic")
	clients    = flag.Int("clients", 200, "connected clients")
	workspaces = flag.Int("workspaces", 0, "workspaces the clients belong to (0 = one each)")
	visitors   = flag.Int("visitors", 16, "concurrent visitors")
	oneClient  = flag.Bool("one-client", false, "slow, download and upload: send every visitor to the client that connected last")
	size       = flag.Int64("size", 100<<20, "bytes per transfer")
	duration   = flag.Duration("duration", 20*time.Second, "measured time")
	verifyTime = flag.Duration("verify-time", 80*time.Millisecond, "how long the fake web app takes to check a credential")
	delay      = flag.Duration("delay", 0, "extra delay on everything sent to the edge, which adds that much to every round trip (Linux, root)")
	label      = flag.String("label", "", "name for this run in the results")
	idleRate   = flag.Int("idle-rate", 50, "idle scenario: requests per second across all clients; 0 for keepalives only")
	out        = flag.String("out", "results.jsonl", "file to append the result to")
)

type result map[string]any

func main() {
	flag.Parse()
	slog.SetDefault(slog.New(slog.NewTextHandler(io.Discard, nil)))
	r := result{
		"label": *label, "scenario": *scenario, "one_client": *oneClient, "transport": *transport, "binary": *edgeBinary,
		"config": *config, "env": *env,
	}
	if err := run(r); err != nil {
		r["failed"] = err.Error()
	}
	line, _ := json.Marshal(r)
	fmt.Printf("RESULT %s\n", line)
	f, err := os.OpenFile(*out, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		fmt.Println(err)
		os.Exit(1)
	}
	defer f.Close()
	_, _ = f.Write(append(line, '\n'))
}

func run(r result) error {
	if *delay > 0 {
		r["delay_ms"] = delay.Milliseconds()
		if err := addDelay("eth0", *delay); err != nil {
			return fmt.Errorf("add delay: %w", err)
		}
	}
	web := &webApp{}
	go func() { _ = http.ListenAndServe(*selfAddr, web) }()
	if err := startEdge(); err != nil {
		return err
	}
	app := startApp()
	stats := watch()
	defer func() {
		stats.report(r)
		r["credential_checks"] = web.checks.Load()
	}()

	scenarios := map[string]func(result, *sampler, int) error{
		"idle": idle, "noisy": noisy, "burst": burst, "slow": slow, "storm": storm, "limits": limits,
		"download": transfer, "upload": transfer,
	}
	f := scenarios[*scenario]
	if f == nil {
		return fmt.Errorf("unknown scenario %q", *scenario)
	}
	return f(r, stats, app)
}

// ---- the parts around the edge ----

// webApp answers verify-token. The token is the workspace's name.
type webApp struct{ checks atomic.Int64 }

func (a *webApp) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/api/internal/verify-token" {
		http.NotFound(w, r)
		return
	}
	a.checks.Add(1)
	var body struct{ Token string }
	_ = json.NewDecoder(r.Body).Decode(&body)
	time.Sleep(*verifyTime)
	limit := 1000
	if strings.HasPrefix(body.Token, "free") {
		limit = 25
	}
	_ = json.NewEncoder(w).Encode(map[string]any{"kind": "key", "slug": body.Token, "max_tunnels": limit})
}

func startEdge() error {
	yaml := fmt.Sprintf(`base_domain: %s
listen_https: ":443"
acme_email: perf@example.com
acme_ca: "off"
dns_provider: stub
token_store: http://%s/api/internal/verify-token
data_dir: /tmp/beamd
metrics_token: perf
`, baseDomain, *selfAddr)
	if !strings.Contains(*config, "disable_quic") {
		yaml += "disable_quic: false\n"
	}
	if *config != "" {
		yaml += strings.ReplaceAll(*config, ";", "\n") + "\n"
	}
	vars := []string{"BEAMD_AUTH_VERIFY_SECRET=perf"}
	if *env != "" {
		vars = append(vars, strings.Split(*env, ",")...)
	}
	body, _ := json.Marshal(map[string]any{"config": yaml, "binary": *edgeBinary, "env": vars})
	var err error
	for range 50 { // edgehost may still be starting
		var resp *http.Response
		if resp, err = http.Post(*control+"/start", "application/json", bytes.NewReader(body)); err == nil {
			msg, _ := io.ReadAll(resp.Body)
			_ = resp.Body.Close()
			if resp.StatusCode != http.StatusOK {
				return fmt.Errorf("start edge: %s", msg)
			}
			break
		}
		time.Sleep(200 * time.Millisecond)
	}
	if err != nil {
		return err
	}
	for range 100 {
		if c, err := net.DialTimeout("tcp", *edgeAddr, time.Second); err == nil {
			_ = c.Close()
			return nil
		}
		time.Sleep(100 * time.Millisecond)
	}
	resp, err := http.Get(*control + "/log")
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	log, _ := io.ReadAll(resp.Body)
	return fmt.Errorf("edge did not start:\n%s", log)
}

// startApp is the local app behind every tunnel.
func startApp() int {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		panic(err)
	}
	payload := make([]byte, 128<<10)
	for i := range payload {
		payload[i] = byte(rand.Uint32())
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/ping", func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "ok") })
	mux.HandleFunc("/sleep", func(w http.ResponseWriter, r *http.Request) {
		ms, _ := strconv.Atoi(r.URL.Query().Get("ms"))
		select {
		case <-time.After(time.Duration(ms) * time.Millisecond):
		case <-r.Context().Done():
		}
		_, _ = io.WriteString(w, "ok")
	})
	mux.HandleFunc("/bytes", func(w http.ResponseWriter, r *http.Request) {
		n, _ := strconv.ParseInt(r.URL.Query().Get("n"), 10, 64)
		w.Header().Set("Content-Length", strconv.FormatInt(n, 10))
		for n > 0 {
			m, err := w.Write(payload[:min(n, int64(len(payload)))])
			if err != nil {
				return
			}
			n -= int64(m)
		}
	})
	mux.HandleFunc("/upload", func(w http.ResponseWriter, r *http.Request) {
		n, _ := io.Copy(io.Discard, r.Body)
		_, _ = fmt.Fprint(w, n)
	})
	go func() { _ = http.Serve(ln, mux) }()
	return ln.Addr().(*net.TCPAddr).Port
}

func connect(workspace string) (*client.Client, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	return client.Connect(ctx, *edgeAddr, workspace, client.Options{
		InsecureSkipVerify: true, Transport: *transport, RegisterTimeout: 20 * time.Second,
	})
}

type tunnel struct {
	client *client.Client
	host   string
}

// connectAll connects n clients, each with one tunnel, and spreads them over
// the workspaces.
func connectAll(n, port int) ([]tunnel, error) {
	if n == 0 {
		return nil, nil
	}
	groups := *workspaces
	if groups == 0 {
		groups = n
	}
	tunnels := make([]tunnel, n)
	add := func(i int) error {
		workspace, name := fmt.Sprintf("w%d", i%groups), fmt.Sprintf("t%d", i)
		c, err := connect(workspace)
		if err != nil {
			return fmt.Errorf("client %d: %w", i, err)
		}
		if _, err := c.Register(name, port); err != nil {
			return fmt.Errorf("tunnel %d: %w", i, err)
		}
		tunnels[i] = tunnel{c, name + "-" + workspace + "." + baseDomain}
		return nil
	}
	// The last client connects after all the others, for -one-client.
	if err := parallel(n-1, 32, add); err != nil {
		return nil, err
	}
	return tunnels, add(n - 1)
}

func parallel(n, width int, do func(i int) error) error {
	var wg sync.WaitGroup
	slots := make(chan struct{}, width)
	errs := make([]error, n)
	for i := range n {
		slots <- struct{}{}
		wg.Go(func() {
			errs[i] = do(i)
			<-slots
		})
	}
	wg.Wait()
	return errors.Join(errs...)
}

// visitor is a browser's side of the public connection.
var visitor = &http.Client{Transport: &http.Transport{
	DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{Timeout: 10 * time.Second}).DialContext(ctx, "tcp", *edgeAddr)
	},
	TLSClientConfig:     &tls.Config{InsecureSkipVerify: true}, //nolint:gosec // the edge under test is self-signed
	MaxIdleConnsPerHost: 1024,
	IdleConnTimeout:     time.Minute,
}}

// get returns the status and the bytes read. A cut-short body is an error.
func get(ctx context.Context, host, path string) (int, int64, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://"+host+path, nil)
	if err != nil {
		return 0, 0, err
	}
	return send(req)
}

func send(req *http.Request) (int, int64, error) {
	resp, err := visitor.Do(req)
	if err != nil {
		return 0, 0, err
	}
	defer resp.Body.Close()
	n, err := io.Copy(io.Discard, resp.Body)
	return resp.StatusCode, n, err
}

// tally collects how a group of requests went.
type tally struct {
	mu       sync.Mutex
	took     []float64 // ms, successful requests
	statuses map[string]int
}

func (t *tally) add(started time.Time, status int, err error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.statuses == nil {
		t.statuses = map[string]int{}
	}
	switch {
	case err != nil:
		t.statuses["error"]++
	default:
		t.statuses[strconv.Itoa(status)]++
		if status == http.StatusOK {
			t.took = append(t.took, float64(time.Since(started).Microseconds())/1000)
		}
	}
}

func (t *tally) summary() result {
	t.mu.Lock()
	defer t.mu.Unlock()
	r := result{"by_status": t.statuses}
	if len(t.took) > 0 {
		slices.Sort(t.took)
		at := func(q float64) float64 { return round(t.took[int(q*float64(len(t.took)-1))]) }
		r["p50_ms"], r["p95_ms"], r["p99_ms"], r["max_ms"] = at(.5), at(.95), at(.99), at(1)
	}
	return r
}

func round(v float64) float64 { return math.Round(v*10) / 10 }

// pingAll requests /ping from the tunnels in turn, at rate per second, until
// ctx ends.
func pingAll(ctx context.Context, tunnels []tunnel, rate int) *tally {
	t := &tally{}
	var wg sync.WaitGroup
	tick := time.NewTicker(time.Second / time.Duration(rate))
	defer tick.Stop()
	for i := 0; ; i++ {
		select {
		case <-ctx.Done():
			wg.Wait()
			return t
		case <-tick.C:
			wg.Go(func() {
				started := time.Now()
				status, _, err := get(context.WithoutCancel(ctx), tunnels[i%len(tunnels)].host, "/ping")
				t.add(started, status, err)
			})
		}
	}
}

// ---- what the edge costs ----

type hostStats struct {
	Running      bool    `json:"running"`
	RSS          float64 `json:"rss_mib"`
	PeakRSS      float64 `json:"peak_rss_mib"`
	CPUSeconds   float64 `json:"cpu_seconds"`
	HostCPUBusy  float64 `json:"host_cpu_busy_seconds"`
	MemAvailable float64 `json:"mem_available_mib"`
	TCPMemory    float64 `json:"tcp_memory_mib"`
	CPUs         float64 `json:"cpus"`
}

func readStats() (s hostStats, err error) {
	resp, err := (&http.Client{Timeout: 5 * time.Second}).Get(*control + "/stats")
	if err != nil {
		return s, err
	}
	defer resp.Body.Close()
	return s, json.NewDecoder(resp.Body).Decode(&s)
}

type sampler struct {
	mu                                     sync.Mutex
	peakRSS, peakTCP, lowMem               float64
	started                                hostStats
	startedAt                              time.Time
	edgeCPU, hostCPU, idleRSS, measuredFor float64
	died                                   bool
}

func watch() *sampler {
	s := &sampler{lowMem: math.Inf(1)}
	go func() {
		for range time.Tick(250 * time.Millisecond) {
			now, err := readStats()
			if err != nil {
				continue
			}
			s.mu.Lock()
			s.peakRSS = max(s.peakRSS, now.PeakRSS)
			s.peakTCP = max(s.peakTCP, now.TCPMemory)
			s.lowMem = min(s.lowMem, now.MemAvailable)
			s.died = s.died || !now.Running
			s.mu.Unlock()
		}
	}()
	return s
}

// begin and end bracket the part of a scenario whose CPU use matters.
func (s *sampler) begin() {
	s.started, _ = readStats()
	s.startedAt = time.Now()
}

func (s *sampler) end() {
	now, _ := readStats()
	s.measuredFor = time.Since(s.startedAt).Seconds()
	s.edgeCPU = now.CPUSeconds - s.started.CPUSeconds
	s.hostCPU = now.HostCPUBusy - s.started.HostCPUBusy
	s.idleRSS = now.RSS
}

func (s *sampler) report(r result) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r["peak_rss_mib"], r["peak_tcp_memory_mib"], r["lowest_mem_available_mib"] = round(s.peakRSS), round(s.peakTCP), round(s.lowMem)
	if s.died {
		r["edge_died"] = true
	}
	if s.measuredFor > 0 {
		// Percent of one CPU: 200 is both CPUs of the hosted server.
		r["edge_cpu_percent"], r["host_cpu_percent"] = round(100*s.edgeCPU/s.measuredFor), round(100*s.hostCPU/s.measuredFor)
		r["rss_mib"] = round(s.idleRSS)
	}
	req, _ := http.NewRequest(http.MethodGet, "https://"+baseDomain+"/metrics", nil)
	req.Header.Set("Authorization", "Bearer perf")
	resp, err := visitor.Do(req)
	if err != nil {
		return
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	counters := map[string]string{}
	for line := range strings.Lines(string(body)) {
		name, value, _ := strings.Cut(strings.TrimSpace(line), " ")
		if value != "0" && (strings.HasPrefix(name, "beam_transport_capacity_rejections") || strings.HasPrefix(name, "beam_transport_stream_wait")) {
			counters[strings.TrimPrefix(name, "beam_transport_")] = value
		}
	}
	r["counters"] = counters
}

// ---- scenarios ----

// idle: many connected clients and a trickle of requests.
func idle(r result, s *sampler, port int) error {
	time.Sleep(3 * time.Second)
	baseline, err := readStats()
	if err != nil {
		return err
	}
	r["baseline_rss_mib"] = baseline.RSS
	started := time.Now()
	tunnels, err := connectAll(*clients, port)
	r["clients"], r["connect_seconds"] = *clients, round(time.Since(started).Seconds())
	if err != nil {
		return err
	}
	time.Sleep(3 * time.Second)
	ctx, cancel := context.WithTimeout(context.Background(), *duration)
	defer cancel()
	s.begin()
	if *clients > 0 && *idleRate > 0 {
		r["pings"] = pingAll(ctx, tunnels, *idleRate).summary()
	} else {
		<-ctx.Done()
	}
	s.end()
	r["rss_delta_mib"] = s.idleRSS - baseline.RSS
	r["idle_rate"] = *idleRate
	r["measured_seconds"] = s.measuredFor
	r["edge_cpu_seconds"] = s.edgeCPU
	for _, t := range tunnels {
		if d := t.client.Diagnostics(); d.ReconnectCount > 0 {
			return fmt.Errorf("a client was disconnected: %s", d.LastCloseReason)
		}
	}
	return nil
}

// noisy: one workspace asks for far more than its share while others make small
// requests. Quiet latency is measured without the noise and then with it.
func noisy(r result, s *sampler, port int) error {
	quiet, err := connectAll(*clients, port)
	if err != nil {
		return err
	}
	var loud []tunnel
	for i := range 4 {
		c, err := connect("noisy")
		if err != nil {
			return err
		}
		name := fmt.Sprintf("n%d", i)
		if _, err := c.Register(name, port); err != nil {
			return err
		}
		loud = append(loud, tunnel{c, name + "-noisy." + baseDomain})
	}
	half := *duration / 2
	ctx, cancel := context.WithTimeout(context.Background(), half)
	r["quiet_alone"] = pingAll(ctx, quiet, 100).summary()
	cancel()

	ctx, cancel = context.WithTimeout(context.Background(), half)
	defer cancel()
	noise := &tally{}
	var bytes atomic.Int64
	var wg sync.WaitGroup
	for i := range *visitors {
		wg.Go(func() {
			for ctx.Err() == nil {
				path := "/sleep?ms=300"
				if i%8 == 0 {
					path = "/bytes?n=20000000"
				}
				started := time.Now()
				status, n, err := get(ctx, loud[i%len(loud)].host, path)
				if ctx.Err() == nil {
					noise.add(started, status, err)
				}
				bytes.Add(n)
				if status == http.StatusServiceUnavailable {
					time.Sleep(100 * time.Millisecond)
				}
			}
		})
	}
	time.Sleep(time.Second)
	s.begin()
	r["quiet_beside_noise"] = pingAll(ctx, quiet, 100).summary()
	s.end()
	wg.Wait()
	r["noise"], r["noise_mb_per_second"] = noise.summary(), round(float64(bytes.Load())/1e6/half.Seconds())
	return nil
}

// burst: the traffic that caused the 503s in docs/production-stream-capacity.md.
// 59 requests stay open and 116 more arrive at once, every second.
func burst(r result, s *sampler, port int) error {
	tunnels, err := connectAll(1, port)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), *duration)
	defer cancel()
	for range 59 {
		go func() { _, _, _ = get(ctx, tunnels[0].host, "/sleep?ms=600000") }()
	}
	time.Sleep(time.Second)
	arrivals := &tally{}
	var wg sync.WaitGroup
	s.begin()
	for tick := time.NewTicker(time.Second); ctx.Err() == nil; {
		for range 116 {
			wg.Go(func() {
				started := time.Now()
				status, _, err := get(context.WithoutCancel(ctx), tunnels[0].host, "/sleep?ms=150")
				arrivals.add(started, status, err)
			})
		}
		select {
		case <-tick.C:
		case <-ctx.Done():
		}
	}
	wg.Wait()
	s.end()
	r["burst"] = arrivals.summary()
	return nil
}

// transfer: visitors downloading or uploading at full speed.
func transfer(r result, s *sampler, port int) error {
	tunnels, err := connectAll(*clients, port)
	if err != nil {
		return err
	}
	pinged := tunnels
	if *oneClient {
		tunnels = tunnels[len(tunnels)-1:]
	}
	ctx, cancel := context.WithTimeout(context.Background(), *duration)
	defer cancel()
	t := &tally{}
	var moved atomic.Int64
	pings := make(chan *tally, 1)
	go func() { pings <- pingAll(ctx, pinged, 20) }()
	s.begin()
	started := time.Now()
	_ = parallel(*visitors, *visitors, func(i int) error {
		host := tunnels[i%len(tunnels)].host
		for ctx.Err() == nil {
			started := time.Now()
			var status int
			var err error
			if *scenario == "upload" {
				body := &counter{n: *size, moved: &moved}
				req, _ := http.NewRequestWithContext(ctx, http.MethodPost, "https://"+host+"/upload", body)
				req.ContentLength = *size
				status, _, err = send(req)
			} else {
				var resp *http.Response
				req, _ := http.NewRequestWithContext(ctx, http.MethodGet, fmt.Sprintf("https://%s/bytes?n=%d", host, *size), nil)
				if resp, err = visitor.Do(req); err == nil {
					_, err = io.Copy(&counter{moved: &moved}, resp.Body)
					status = resp.StatusCode
					_ = resp.Body.Close()
				}
			}
			if ctx.Err() == nil {
				t.add(started, status, err)
			}
		}
		return nil
	})
	elapsed := time.Since(started).Seconds()
	s.end()
	r["clients"], r["visitors"], r["size_mib"] = *clients, *visitors, *size>>20
	r["mb_per_second"], r["transfers"], r["pings"] = round(float64(moved.Load())/1e6/elapsed), t.summary(), (<-pings).summary()
	return nil
}

// counter is an endless-until-n reader or a discarding writer that counts.
type counter struct {
	n     int64
	moved *atomic.Int64
}

func (c *counter) Read(p []byte) (int, error) {
	if c.n == 0 {
		return 0, io.EOF
	}
	m := min(c.n, int64(len(p)))
	c.n -= m
	c.moved.Add(m)
	return int(m), nil
}

func (c *counter) Write(p []byte) (int, error) {
	c.moved.Add(int64(len(p)))
	return len(p), nil
}

// slow: every visitor asks for a large file and doesn't read it, so all the
// windows fill up. This is the most memory traffic can make the edge hold. With
// -one-client it shows what a few such visitors do to the rest of that client.
func slow(r result, s *sampler, port int) error {
	tunnels, err := connectAll(*clients, port)
	if err != nil {
		return err
	}
	targets := tunnels
	if *oneClient {
		targets = tunnels[len(tunnels)-1:]
	}
	var opened, refused atomic.Int64
	conns := make([]net.Conn, *visitors)
	_ = parallel(*visitors, 64, func(i int) error {
		host := targets[i%len(targets)].host
		raw, err := net.Dial("tcp", *edgeAddr)
		if err != nil {
			return err
		}
		_ = raw.(*net.TCPConn).SetReadBuffer(16 << 10)
		c := tls.Client(raw, &tls.Config{InsecureSkipVerify: true, ServerName: host}) //nolint:gosec // self-signed
		conns[i] = c
		if _, err := fmt.Fprintf(c, "GET /bytes?n=%d HTTP/1.1\r\nHost: %s\r\n\r\n", *size, host); err != nil {
			return err
		}
		head := make([]byte, 12)
		if _, err := io.ReadFull(c, head); err != nil {
			return err
		}
		if string(head) == "HTTP/1.1 200" {
			opened.Add(1)
		} else {
			refused.Add(1)
		}
		return nil
	})
	time.Sleep(10 * time.Second) // let the windows fill
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	s.begin()
	r["pings"] = pingAll(ctx, targets, 20).summary()
	s.end()
	r["visitors"], r["stalled"], r["refused"] = *visitors, opened.Load(), refused.Load()
	for _, c := range conns {
		if c != nil {
			_ = c.Close()
		}
	}
	return nil
}

// storm: the edge restarts and every client comes back at once.
func storm(r result, s *sampler, port int) error {
	tunnels, err := connectAll(*clients, port)
	if err != nil {
		return err
	}
	r["clients"] = *clients
	if err := startEdge(); err != nil {
		return err
	}
	up := time.Now()
	s.begin()
	defer s.end()
	left := slices.Clone(tunnels)
	half := false
	for time.Since(up) < time.Minute {
		var mu sync.Mutex
		var still []tunnel
		_ = parallel(len(left), 32, func(i int) error {
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			defer cancel()
			if status, _, err := get(ctx, left[i].host, "/ping"); err != nil || status != http.StatusOK {
				mu.Lock()
				still = append(still, left[i])
				mu.Unlock()
			}
			return nil
		})
		left = still
		if !half && len(left) <= len(tunnels)/2 {
			half = true
			r["half_back_seconds"] = round(time.Since(up).Seconds())
		}
		if len(left) == 0 {
			r["all_back_seconds"] = round(time.Since(up).Seconds())
			return nil
		}
		time.Sleep(200 * time.Millisecond)
	}
	return fmt.Errorf("%d of %d tunnels still down a minute after the restart", len(left), len(tunnels))
}

// limits: go over each limit in turn, and check after each that a quiet
// workspace is still served.
func limits(r result, _ *sampler, port int) error {
	quiet, err := connect("quiet")
	if err != nil {
		return err
	}
	if _, err := quiet.Register("web", port); err != nil {
		return err
	}
	check := func(step string) {
		started := time.Now()
		status, _, err := get(context.Background(), "web-quiet."+baseDomain, "/ping")
		r["quiet_after_"+step] = fmt.Sprintf("%d in %d ms (%v)", status, time.Since(started).Milliseconds(), err)
	}

	free, err := connect("free")
	if err != nil {
		return err
	}
	open := 0
	for ; open < 1100; open++ {
		if _, err = free.Register(fmt.Sprintf("t%d", open), port); err != nil {
			break
		}
	}
	r["free_tunnels_open"], r["free_tunnel_refusal"] = open, fmt.Sprint(err)
	paid, err := connect("paid")
	if err != nil {
		return err
	}
	for open = 0; open < 1100; open++ {
		if _, err = paid.Register(fmt.Sprintf("t%d", open), port); err != nil {
			break
		}
	}
	r["paid_tunnels_open"], r["paid_tunnel_refusal"] = open, fmt.Sprint(err)
	check("tunnels")

	hold := func(host string, n int) (*tally, context.CancelFunc) {
		ctx, cancel := context.WithCancel(context.Background())
		t := &tally{}
		for range n {
			go func() {
				started := time.Now()
				status, _, err := get(ctx, host, "/sleep?ms=8000")
				t.add(started, status, err)
			}()
		}
		return t, cancel
	}
	one, _ := hold("t0-paid."+baseDomain, 400)
	time.Sleep(time.Second)
	check("one_client_400_requests")
	time.Sleep(12 * time.Second)
	r["one_client_400_requests"] = one.summary()

	var crowd []*client.Client
	for {
		c, err := connect("paid")
		if err != nil {
			r["workspace_clients"], r["workspace_client_refusal"] = len(crowd)+1, err.Error()
			break
		}
		crowd = append(crowd, c)
	}
	check("workspace_clients")
	for i, c := range crowd {
		if _, err := c.Register(fmt.Sprintf("c%d", i), port); err != nil && i == 0 {
			r["crowd_register"] = err.Error() // the workspace is at its tunnel limit
		}
	}

	total := len(crowd) + 3
	for i := 0; ; i++ {
		if _, err := connect(fmt.Sprintf("fill%d", i)); err != nil {
			r["total_clients"], r["total_client_refusal"] = total, err.Error()
			break
		}
		total++
	}
	check("total_clients")

	// Connections that never say who they are.
	silent := make([]net.Conn, 0, 2000)
	for range 2000 {
		c, err := tls.DialWithDialer(&net.Dialer{Timeout: 5 * time.Second}, "tcp", *edgeAddr,
			&tls.Config{InsecureSkipVerify: true, NextProtos: []string{"beam/1"}}) //nolint:gosec // self-signed
		if err != nil {
			continue
		}
		silent = append(silent, c)
	}
	r["silent_connections_opened"] = len(silent)
	check("silent_connections")
	for _, c := range silent {
		_ = c.Close()
	}
	return nil
}
