package main

import (
	"os"
	"reflect"
	"testing"

	"github.com/dynamismlabs/beamd/internal/config"
)

func TestHoistFlags(t *testing.T) {
	vf := map[string]bool{"as": true, "config": true}
	cases := []struct {
		name string
		in   []string
		want []string
	}{
		{"flags already first", []string{"--as", "api", "3000"}, []string{"--as", "api", "3000"}},
		{"flag after positional", []string{"3000", "--as", "api"}, []string{"--as", "api", "3000"}},
		{"bare bool flags hoisted, no value grabbed", []string{"3000", "-d", "--json"}, []string{"-d", "--json", "3000"}},
		{"value flag grabs its value", []string{"3000", "--as", "api", "-d"}, []string{"--as", "api", "-d", "3000"}},
		{"equals form is not value-consuming", []string{"3000", "--as=api"}, []string{"--as=api", "3000"}},
		{"lone dash is positional", []string{"-", "3000"}, []string{"-", "3000"}},
		{"non-value flag does not grab next", []string{"--json", "3000"}, []string{"--json", "3000"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := hoistFlags(tc.in, vf); !reflect.DeepEqual(got, tc.want) {
				t.Errorf("hoistFlags(%v) = %v, want %v", tc.in, got, tc.want)
			}
		})
	}
}

func TestNormalizeServerAddr(t *testing.T) {
	cases := map[string]string{
		"demobeamd.dynami.sm":          "demobeamd.dynami.sm:443",
		"demobeamd.dynami.sm:443":      "demobeamd.dynami.sm:443",
		"demobeamd.dynami.sm:8443":     "demobeamd.dynami.sm:8443",
		"https://demobeamd.dynami.sm":  "demobeamd.dynami.sm:443",
		"https://demobeamd.dynami.sm/": "demobeamd.dynami.sm:443",
		"http://x.com:8443":            "x.com:8443",
		"  x.com  ":                    "x.com:443",
		"":                             "",
	}
	for in, want := range cases {
		if got := normalizeServerAddr(in); got != want {
			t.Errorf("normalizeServerAddr(%q) = %q, want %q", in, got, want)
		}
	}
}

// controlPlaneHost: production by default (baked in code), overridable at runtime
// with BEAMD_DEFAULT_HOST so the same published binary can target staging/dev.
func TestControlPlaneHost(t *testing.T) {
	orig := DefaultHost
	defer func() { DefaultHost = orig }()
	DefaultHost = "beamd.ai"

	t.Setenv("BEAMD_DEFAULT_HOST", "") // empty → treated as unset
	if got := controlPlaneHost(); got != "beamd.ai" {
		t.Errorf("no env: controlPlaneHost() = %q, want the baked default beamd.ai", got)
	}

	t.Setenv("BEAMD_DEFAULT_HOST", "staging.beamd.ai")
	if got := controlPlaneHost(); got != "staging.beamd.ai" {
		t.Errorf("env override: controlPlaneHost() = %q, want staging.beamd.ai", got)
	}
}

func TestMustTransportUsesCredentialKindAndPreservesPrecedence(t *testing.T) {
	t.Setenv(config.TransportEnvVar, "placeholder")
	if err := os.Unsetenv(config.TransportEnvVar); err != nil {
		t.Fatal(err)
	}

	cases := []struct {
		name string
		cfg  config.Client
		want string
	}{
		{name: "hosted session default", cfg: config.Client{Kind: "session"}, want: config.TransportAuto},
		{name: "self-hosted token default", cfg: config.Client{Kind: "token"}, want: config.TransportTCP},
		{name: "standalone config default", cfg: config.Client{}, want: config.TransportTCP},
		{
			name: "explicit account pin",
			cfg:  config.Client{Kind: "session", Transport: config.TransportTCP},
			want: config.TransportTCP,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := mustTransport(&tc.cfg); got != tc.want {
				t.Errorf("mustTransport(%+v) = %q, want %q", tc.cfg, got, tc.want)
			}
		})
	}

	t.Setenv(config.TransportEnvVar, config.TransportQUIC)
	if got := mustTransport(&config.Client{Kind: "session", Transport: config.TransportTCP}); got != config.TransportQUIC {
		t.Errorf("environment override = %q, want quic", got)
	}
}

func TestTransportForAccountRefresh(t *testing.T) {
	t.Setenv("HOME", t.TempDir())

	got, err := transportForAccountRefresh("edge.example.com:443")
	if err != nil || got != "" {
		t.Fatalf("new account transport = %q, %v; want empty, nil", got, err)
	}

	if err := config.SaveAccount(&config.Account{
		Server:    "edge.example.com:443",
		Token:     "old-token",
		Kind:      "session",
		Transport: config.TransportTCP,
	}); err != nil {
		t.Fatal(err)
	}
	got, err = transportForAccountRefresh("edge.example.com:443")
	if err != nil || got != config.TransportTCP {
		t.Fatalf("refreshed account transport = %q, %v; want tcp, nil", got, err)
	}
}
