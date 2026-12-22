//go:build linux

// edgehost runs the edge under test on the machine being load-tested and
// reports what the edge costs there. test/perf/edgeload drives it over HTTP.
//
// On a Linux server, run it as any user next to a beamd binary. It is also the
// init process of the two throwaway VMs that scripts/perf-edge.sh boots. In the
// one that generates load it runs edgeload once and powers off.
//
//	POST /start  {"config": "<yaml>", "env": ["K=V"], "binary": "beamd"}
//	POST /stop
//	GET  /stats
//	GET  /log
//
// It has no authentication and starts processes on request. Only run it on a
// machine made for the test, on a private network.
package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

type host struct {
	dir      string // config, data and log
	binaries string

	mu   sync.Mutex
	edge *exec.Cmd
	done chan struct{}
}

func main() {
	addr := flag.String("addr", ":9900", "control address")
	dir := flag.String("dir", ".", "directory that holds the beamd binaries and gets config, data and log")
	flag.Parse()
	h := &host{dir: *dir, binaries: *dir}
	if os.Getpid() == 1 {
		h.dir = "/tmp"
		h.binaries = "/perf"
		setUpVM()
		if os.Getenv("PERF_ROLE") == "load" {
			runLoad(h.binaries)
		}
	}
	addrs, _ := net.InterfaceAddrs()
	fmt.Printf("edgehost ready: %v\n", addrs)

	http.HandleFunc("POST /start", h.start)
	http.HandleFunc("POST /stop", func(w http.ResponseWriter, _ *http.Request) { h.stop() })
	http.HandleFunc("GET /stats", h.stats)
	http.HandleFunc("GET /log", func(w http.ResponseWriter, r *http.Request) {
		http.ServeFile(w, r, filepath.Join(h.dir, "edge.log"))
	})
	log.Fatal(http.ListenAndServe(*addr, nil))
}

// setUpVM does what an init system would, and matches the hosted server's
// settings from docs/setup.md.
func setUpVM() {
	for _, m := range [][3]string{
		{"proc", "/proc", "proc"}, {"sysfs", "/sys", "sysfs"}, {"tmpfs", "/tmp", "tmpfs"},
		{"perf", "/perf", "virtiofs"},
	} {
		if err := syscall.Mount(m[0], m[1], m[2], 0, ""); err != nil {
			fmt.Println("mount", m[1], err)
		}
	}
	for name, value := range map[string]string{
		"net/core/rmem_max": "7340032", "net/core/wmem_max": "7340032", "net/core/somaxconn": "4096",
	} {
		if err := os.WriteFile("/proc/sys/"+name, []byte(value), 0o644); err != nil {
			fmt.Println("sysctl", name, err)
		}
	}
	limit := syscall.Rlimit{Cur: 65536, Max: 65536}
	if err := syscall.Setrlimit(syscall.RLIMIT_NOFILE, &limit); err != nil {
		fmt.Println("rlimit", err)
	}
}

// runLoad runs edgeload with the arguments in /perf/args, one per line, and
// powers the VM off. Its results and messages land in /perf.
func runLoad(shared string) {
	defer func() { _ = syscall.Reboot(syscall.LINUX_REBOOT_CMD_POWER_OFF) }()
	args := strings.Split(strings.TrimSpace(read(filepath.Join(shared, "args"))), "\n")
	binary := "/tmp/edgeload"
	if err := os.WriteFile(binary, []byte(read(filepath.Join(shared, "edgeload"))), 0o755); err != nil {
		fmt.Println(err)
		return
	}
	cmd := exec.Command(binary, args...)
	cmd.Dir = shared
	cmd.Stdout, cmd.Stderr = os.Stdout, os.Stdout
	if err := cmd.Run(); err != nil {
		fmt.Println("edgeload:", err)
	}
	syscall.Sync()
}

func (h *host) start(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Config, Binary string
		Env            []string
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	h.stop()
	h.mu.Lock()
	defer h.mu.Unlock()
	config := filepath.Join(h.dir, "beamd.yaml")
	if err := os.WriteFile(config, []byte(req.Config), 0o600); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	out, err := os.Create(filepath.Join(h.dir, "edge.log"))
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	defer out.Close()
	// Run a copy: the VM can't execute from the shared directory.
	binary := filepath.Join(h.dir, "edge-under-test")
	if body, err := os.ReadFile(filepath.Join(h.binaries, filepath.Base(req.Binary))); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	} else if err := os.WriteFile(binary, body, 0o755); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	cmd := exec.Command(binary, "serve", "--config", config)
	cmd.Env = append(os.Environ(), req.Env...)
	cmd.Stdout, cmd.Stderr = out, out
	if err := cmd.Start(); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	h.edge, h.done = cmd, make(chan struct{})
	go func(done chan struct{}) {
		_ = cmd.Wait()
		close(done)
	}(h.done)
}

func (h *host) stop() {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.edge == nil {
		return
	}
	_ = h.edge.Process.Signal(syscall.SIGTERM)
	select {
	case <-h.done:
	case <-time.After(12 * time.Second):
		_ = h.edge.Process.Kill()
		<-h.done
	}
	h.edge = nil
}

// Stats is one reading. Memory is in MiB.
type Stats struct {
	Running      bool    `json:"running"`
	RSS          float64 `json:"rss_mib"`
	PeakRSS      float64 `json:"peak_rss_mib"`
	CPUSeconds   float64 `json:"cpu_seconds"`
	HostCPUBusy  float64 `json:"host_cpu_busy_seconds"`
	MemTotal     float64 `json:"mem_total_mib"`
	MemAvailable float64 `json:"mem_available_mib"`
	TCPMemory    float64 `json:"tcp_memory_mib"`
	CPUs         int     `json:"cpus"`
}

func (h *host) stats(w http.ResponseWriter, _ *http.Request) {
	h.mu.Lock()
	edge, done := h.edge, h.done
	h.mu.Unlock()

	mem := fields("/proc/meminfo")
	s := Stats{MemTotal: mem["MemTotal:"] / 1024, MemAvailable: mem["MemAvailable:"] / 1024}
	const ticks = 100 // USER_HZ
	for line := range strings.Lines(read("/proc/stat")) {
		f := strings.Fields(line)
		switch {
		case len(f) > 8 && f[0] == "cpu":
			for i, v := range f[1:9] {
				if i != 3 && i != 4 { // idle, iowait
					n, _ := strconv.ParseFloat(v, 64)
					s.HostCPUBusy += n / ticks
				}
			}
		case strings.HasPrefix(line, "cpu"):
			s.CPUs++
		}
	}
	for line := range strings.Lines(read("/proc/net/sockstat")) {
		if f := strings.Fields(line); len(f) > 2 && f[0] == "TCP:" {
			pages, _ := strconv.ParseFloat(f[len(f)-1], 64)
			s.TCPMemory = pages * 4096 / (1 << 20)
		}
	}
	if edge != nil {
		select {
		case <-done:
		default:
			s.Running = true
			proc := fmt.Sprintf("/proc/%d/", edge.Process.Pid)
			status := fields(proc + "status")
			s.RSS, s.PeakRSS = status["VmRSS:"]/1024, status["VmHWM:"]/1024
			// Fields after the command name, which may contain spaces.
			_, rest, _ := strings.Cut(read(proc+"stat"), ") ")
			if f := strings.Fields(rest); len(f) > 13 {
				user, _ := strconv.ParseFloat(f[11], 64)
				system, _ := strconv.ParseFloat(f[12], 64)
				s.CPUSeconds = (user + system) / ticks
			}
		}
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(s)
}

func read(path string) string {
	b, _ := os.ReadFile(path)
	return string(b)
}

// fields parses "Name:  123 kB" lines.
func fields(path string) map[string]float64 {
	out := map[string]float64{}
	for line := range strings.Lines(read(path)) {
		if f := strings.Fields(line); len(f) >= 2 {
			out[f[0]], _ = strconv.ParseFloat(f[1], 64)
		}
	}
	return out
}
