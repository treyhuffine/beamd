package config

import (
	"reflect"
	"strings"
	"testing"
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
	cfg.MaxStreamsTotal = DefaultMaxStreamsTotal
	cfg.ListenHTTPS = ":8443"
	mutate(cfg)
	return cfg, cfg.FinalizeRuntime()
}

// heldAtWorst is the memory the windows take when every stream slot is held by a
// visitor who stopped reading.
func heldAtWorst(cfg *Server) (yamux, quic int64) {
	streams := int64(cfg.MaxStreamsTotal)
	return cfg.YamuxStreamWindowBytes * streams * 2, cfg.QUICStreamWindowBytes * streams * 3 / 2
}

// With a configured budget, neither transport's windows can take more than it.
func TestWindowsStayInsideTheMemoryBudget(t *testing.T) {
	tests := []struct {
		name      string
		memoryMB  int
		streams   int
		quic      bool
		wantYamux int64
		wantQUIC  int64
	}{
		{"hosted", 2048, 1024, true, 1 << 20, 1398101},
		{"half the streams, twice the window", 2048, 512, true, 2 << 20, 2796202},
		{"small server, TCP only", 256, 256, false, 512 << 10, 0},
		{"small server, QUIC on", 256, 256, true, 512 << 10, 699050},
		{"plenty of memory", 16384, 256, true, 4 << 20, 16 << 20},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg, err := finalize(t, func(s *Server) {
				s.TransportMemoryMB, s.MaxStreamsTotal, s.DisableQUIC = tt.memoryMB, tt.streams, !tt.quic
			})
			if err != nil {
				t.Fatal(err)
			}
			if yamux, quic := heldAtWorst(cfg); max(yamux, quic) > int64(tt.memoryMB)<<20 {
				t.Errorf("windows can take %d (TCP) or %d (QUIC) bytes, budget is %d MiB", yamux, quic, tt.memoryMB)
			}
			if cfg.YamuxStreamWindowBytes != tt.wantYamux || cfg.QUICStreamWindowBytes != tt.wantQUIC {
				t.Errorf("windows = %d and %d, want %d and %d",
					cfg.YamuxStreamWindowBytes, cfg.QUICStreamWindowBytes, tt.wantYamux, tt.wantQUIC)
			}
			again := *cfg
			if err := again.FinalizeRuntime(); err != nil || !reflect.DeepEqual(again, *cfg) {
				t.Errorf("second FinalizeRuntime changed the result: %v\n%+v\n%+v", err, *cfg, again)
			}
		})
	}
}

// Connected clients share the stream slots, so more of them don't make anyone's
// window smaller.
func TestWindowsDoNotDependOnClients(t *testing.T) {
	var want *Server
	for _, sessions := range []int{1, 200, MaxSessionsTotal} {
		cfg, err := finalize(t, func(s *Server) {
			s.TransportMemoryMB, s.MaxSessionsTotal, s.DisableQUIC = 256, sessions, false
		})
		if err != nil {
			t.Fatalf("%d clients: %v", sessions, err)
		}
		if want == nil {
			want = cfg
		}
		if cfg.QUICStreamWindowBytes != want.QUICStreamWindowBytes || cfg.YamuxStreamWindowBytes != want.YamuxStreamWindowBytes {
			t.Errorf("%d clients: windows = %d and %d, want %d and %d", sessions, cfg.YamuxStreamWindowBytes,
				cfg.QUICStreamWindowBytes, want.YamuxStreamWindowBytes, want.QUICStreamWindowBytes)
		}
	}
}

func TestMemoryBudgetRefusesWhatCannotFit(t *testing.T) {
	tests := []struct {
		name   string
		mutate func(*Server)
		want   []string // empty: accepted
	}{
		{"many streams", func(s *Server) {
			s.TransportMemoryMB, s.MaxStreamsTotal = 128, 1024
		}, []string{"max_streams_total=1024", "can take 512 MiB", "transport_memory_mb"}},
		{"too large a window by hand", func(s *Server) {
			s.TransportMemoryMB, s.YamuxStreamWindowBytes = 1024, 4<<20
		}, []string{"max_streams_total=256", "4194304", YamuxWindowEnvVar}},
		{"the largest window that fits by hand", func(s *Server) {
			s.TransportMemoryMB, s.YamuxStreamWindowBytes, s.DisableQUIC = 2048, 4<<20, false
		}, nil},
		{"too small a budget", func(s *Server) {
			s.TransportMemoryMB = 127
		}, []string{"at least 128"}},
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
	if cfg.QUICStreamWindowBytes < MinYamuxStreamWindowBytes {
		t.Errorf("QUIC stream window = %d", cfg.QUICStreamWindowBytes)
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
			if yamux, quic := heldAtWorst(cfg); mib >= 256 && max(yamux, quic) > mib<<20/2 {
				t.Errorf("%d MiB, QUIC off %v: windows can take %d or %d MiB", mib, disableQUIC, yamux>>20, quic>>20)
			}
		}
	}
}

func TestAutomaticCapacityAndWorkspaceDefaults(t *testing.T) {
	real := machineMemory
	t.Cleanup(func() { machineMemory = real })
	for _, tt := range []struct{ memory, clients, streams int64 }{
		{0, 64, 256}, {128, 16, 128}, {512, 64, 128},
		{1024, 128, 128}, {4096, 512, 256}, {65536, 4096, 4096}, {262144, 4096, 8192},
	} {
		machineMemory = func() int64 { return tt.memory << 20 }
		for _, hosted := range []bool{false, true} {
			s := defaultServer()
			s.ListenHTTPS = ":8443"
			if hosted {
				s.TokenStore = "https://control.test/verify-token"
			}
			if err := s.FinalizeRuntime(); err != nil {
				t.Fatal(err)
			}
			if int64(s.MaxSessionsTotal) != tt.clients || int64(s.MaxStreamsTotal) != tt.streams {
				t.Fatalf("%d MiB: clients=%d streams=%d, want %d and %d", tt.memory, s.MaxSessionsTotal, s.MaxStreamsTotal, tt.clients, tt.streams)
			}
			clients, streams := s.MaxSessionsTotal, s.MaxStreamsTotal
			if hosted {
				clients, streams = workspaceShare(clients), workspaceShare(streams)
			}
			if s.MaxSessionsPerWorkspace != clients || s.MaxStreamsPerWorkspace != streams {
				t.Fatalf("hosted=%v workspace clients=%d streams=%d, want %d and %d", hosted, s.MaxSessionsPerWorkspace, s.MaxStreamsPerWorkspace, clients, streams)
			}
			before := *s
			if err := s.FinalizeRuntime(); err != nil || !reflect.DeepEqual(*s, before) {
				t.Fatalf("not idempotent: %v", err)
			}
		}
	}
}

// An older setup may pin the documented 4 MiB window after LoadServer has
// already finalized automatic totals. A second finalization must still start.
func TestAutomaticStreamsKeepDocumentedWindowUpgradeWorking(t *testing.T) {
	real := machineMemory
	t.Cleanup(func() { machineMemory = real })
	for _, memory := range []int64{512, 1024, 4096, 8192, 16384} {
		machineMemory = func() int64 { return memory << 20 }
		cfg := defaultServer()
		cfg.ListenHTTPS = ":8443"
		if err := cfg.FinalizeRuntime(); err != nil {
			t.Fatal(err)
		}
		cfg.YamuxStreamWindowBytes = 4 << 20
		if err := cfg.FinalizeRuntime(); err != nil {
			t.Fatalf("upgrade at %d MiB: %v", memory, err)
		}
	}
}
