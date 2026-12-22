package config

import (
	"reflect"
	"strings"
	"testing"

	"github.com/dynamismlabs/beamd/internal/tunnel"
)

func TestAvailableMemory(t *testing.T) {
	const gib = int64(1) << 30
	meminfo := "MemTotal:        4194304 kB\nMemFree:          100000 kB\n"
	tests := []struct {
		name  string
		files map[string]string
		want  int64
	}{
		{"nothing readable, as on macOS", nil, 0},
		{"plain machine", map[string]string{"/proc/meminfo": meminfo}, 4 * gib},
		{"container limit", map[string]string{
			"/proc/meminfo":             meminfo,
			"/proc/self/cgroup":         "0::/\n",
			"/sys/fs/cgroup/memory.max": "536870912\n",
		}, gib / 2},
		{"systemd MemoryMax on the unit", map[string]string{
			"/proc/meminfo":     meminfo,
			"/proc/self/cgroup": "0::/system.slice/beamd.service\n",
			"/sys/fs/cgroup/system.slice/beamd.service/memory.max": "1073741824\n",
		}, gib},
		{"systemd limit on a parent slice", map[string]string{
			"/proc/meminfo":     meminfo,
			"/proc/self/cgroup": "0::/system.slice/beamd.service\n",
			"/sys/fs/cgroup/system.slice/beamd.service/memory.max": "max\n",
			"/sys/fs/cgroup/system.slice/memory.max":               "2147483648\n",
		}, 2 * gib},
		{"cgroup v1 without a limit", map[string]string{
			"/proc/meminfo": meminfo,
			"/sys/fs/cgroup/memory/memory.limit_in_bytes": "9223372036854771712\n",
		}, 4 * gib},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := availableMemory(func(path string) string { return tt.files[path] })
			if got != tt.want {
				t.Errorf("availableMemory = %d, want %d", got, tt.want)
			}
		})
	}
}

func finalize(t *testing.T, mutate func(*Server)) (*Server, error) {
	t.Helper()
	cfg := defaultServer()
	cfg.ListenHTTPS = ":8443"
	mutate(cfg)
	return cfg, cfg.FinalizeRuntime()
}

// With a configured budget, the windows handed to the transports never add up
// to more than it.
func TestWindowsStayInsideTheMemoryBudget(t *testing.T) {
	tests := []struct {
		name              string
		memoryMB          int
		sessions, streams int
		quic              bool
		wantYamux         int64
		wantConnection    int64
	}{
		{"hosted, QUIC on", 2048, 200, 512, true, 2 << 20, 2684354},
		{"small server, TCP only", 256, 64, 256, false, 1 << 20, 0},
		{"small server, QUIC on", 256, 64, 256, true, 512 << 10, 1 << 20},
		{"plenty of memory", 16384, 64, 256, true, 4 << 20, 16 << 20},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg, err := finalize(t, func(s *Server) {
				s.TransportMemoryMB = tt.memoryMB
				s.MaxSessionsTotal, s.MaxStreamsTotal = tt.sessions, tt.streams
				s.DisableQUIC = !tt.quic
			})
			if err != nil {
				t.Fatal(err)
			}
			yamux := cfg.YamuxStreamWindowBytes * int64(tt.streams)
			quic := cfg.QUICMemory.ConnectionWindow*int64(tt.sessions) + cfg.QUICMemory.SharedWindow
			if budget := int64(tt.memoryMB) << 20; yamux+quic > budget {
				t.Errorf("windows can hold %d + %d bytes, budget is %d", yamux, quic, budget)
			}
			if cfg.YamuxStreamWindowBytes != tt.wantYamux || cfg.QUICMemory.ConnectionWindow != tt.wantConnection {
				t.Errorf("windows = %d and %d, want %d and %d",
					cfg.YamuxStreamWindowBytes, cfg.QUICMemory.ConnectionWindow, tt.wantYamux, tt.wantConnection)
			}
			again := *cfg
			if err := again.FinalizeRuntime(); err != nil || !reflect.DeepEqual(again, *cfg) {
				t.Errorf("second FinalizeRuntime changed the result: %v\n%+v\n%+v", err, *cfg, again)
			}
		})
	}
}

func TestMemoryBudgetRefusesWhatCannotFit(t *testing.T) {
	tests := []struct {
		name   string
		mutate func(*Server)
		want   []string // empty: accepted
	}{
		{"many clients over TCP only need no QUIC memory", func(s *Server) {
			s.TransportMemoryMB, s.MaxSessionsTotal = 256, 1000
		}, nil},
		{"many clients with QUIC on", func(s *Server) {
			s.TransportMemoryMB, s.MaxSessionsTotal, s.DisableQUIC = 256, 1000, false
		}, []string{"max_sessions_total=1000", "transport_memory_mb", "disable_quic"}},
		{"many streams", func(s *Server) {
			s.TransportMemoryMB, s.MaxStreamsTotal = 64, 1024
		}, []string{"max_streams_total=1024", "transport_memory_mb"}},
		{"window by hand leaves QUIC nothing", func(s *Server) {
			s.TransportMemoryMB, s.YamuxStreamWindowBytes, s.DisableQUIC = 1024, 4<<20, false
		}, []string{"max_sessions_total=64", "only 0 MiB"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := finalize(t, tt.mutate)
			if len(tt.want) == 0 {
				if err != nil {
					t.Fatal(err)
				}
				return
			}
			for _, want := range tt.want {
				if err == nil || !strings.Contains(err.Error(), want) {
					t.Errorf("error = %v, want it to mention %q", err, want)
				}
			}
		})
	}
}

// Without transport_memory_mb the budget is a guess, and a guess must not stop
// an edge that ran before the upgrade. This is every limit at its old maximum,
// plus the window docs/setup.md suggested, whatever machine the test runs on.
func TestUpgradeStillStartsWithTheOldMaximums(t *testing.T) {
	cfg, err := finalize(t, func(s *Server) {
		s.DisableQUIC = false
		s.YamuxStreamWindowBytes = 4 << 20
		s.MaxStreamsPerSession, s.MaxStreamsTotal = 128, 256
		s.MaxPreAuthSessions, s.MaxSessionsTotal = 128, 8
	})
	if err != nil {
		t.Fatal(err)
	}
	if cfg.QUICMemory.ConnectionWindow < tunnel.MinQUICConnectionWindow {
		t.Errorf("QUIC connection window = %d", cfg.QUICMemory.ConnectionWindow)
	}
}

// Nor may the new defaults stop one, however small the machine.
func TestDefaultsStartOnASmallMachine(t *testing.T) {
	real := machineMemory
	t.Cleanup(func() { machineMemory = real })
	for _, mib := range []int64{0, 128, 256, 512, 1024, 4096, 65536} {
		machineMemory = func() int64 { return mib << 20 }
		for _, disableQUIC := range []bool{true, false} {
			cfg, err := finalize(t, func(s *Server) { s.DisableQUIC = disableQUIC })
			if err != nil {
				t.Errorf("%d MiB, QUIC off %v: %v", mib, disableQUIC, err)
				continue
			}
			held := cfg.YamuxStreamWindowBytes*int64(cfg.MaxStreamsTotal) +
				cfg.QUICMemory.ConnectionWindow*int64(cfg.MaxSessionsTotal) + cfg.QUICMemory.SharedWindow
			if mib >= 512 && held > (mib<<20)*2/7 {
				t.Errorf("%d MiB, QUIC off %v: windows can hold %d MiB", mib, disableQUIC, held>>20)
			}
		}
	}
}
