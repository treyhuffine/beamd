package main

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/dynamismlabs/beamd/internal/beamdapi"
)

func TestOfAllowance(t *testing.T) {
	for bytes, want := range map[int]string{
		0:             "0 of 5 GB",
		1:             "under 0.1 of 5 GB",
		99_999_999:    "under 0.1 of 5 GB",
		100_000_000:   "0.1 of 5 GB",
		1_000_000_000: "1 of 5 GB",
		4_999_999_999: "4.9 of 5 GB",
		5_000_000_000: "5 of 5 GB",
	} {
		if got := ofAllowance(&beamdapi.PlanStatus{TotalBytes: bytes, IncludedBytes: 5 * gigabyte}); got != want {
			t.Errorf("%d bytes = %q, want %q", bytes, got, want)
		}
	}
}

func TestSizesAndPrices(t *testing.T) {
	for got, want := range map[string]string{
		dataSize(999):                "999 B",
		dataSize(1_000):              "1 KB",
		dataSize(2_500_000):          "2 MB",
		dataSize(12_340_000_000):     "12.3 GB",
		dollars(1000):                "$10",
		dollars(8):                   "$0.08",
		dollars(123_456):             "$1,234.56",
		counted(1, "request"):        "1 request",
		counted(1_234_567, "visit"):  "1,234,567 visits",
		counted(0, "request"):        "0 requests",
		counted(999, "request")[:3]:  "999",
		counted(1000, "request")[:5]: "1,000",
	} {
		if got != want {
			t.Errorf("got %q, want %q", got, want)
		}
	}
}

func TestUsageReportStaysOnOneScreen(t *testing.T) {
	p := &beamdapi.PlanStatus{Name: "Basic", IncludedBytes: 50 * gigabyte}
	for i := range 40 {
		p.Links = append(p.Links, beamdapi.LinkUsage{Name: fmt.Sprint("link", i), Requests: 1, TotalBytes: 5})
	}
	got := usageReport(p)
	if strings.Count(got, "\n") > maxLinksShown+4 || !strings.Contains(got, "and 25 links that used less") {
		t.Errorf("report:\n%s", got)
	}
}

func TestParseSince(t *testing.T) {
	now := time.Date(2026, 12, 31, 15, 0, 0, 0, time.Local)
	for in, want := range map[string]time.Time{
		"":           {},
		"30m":        now.Add(-30 * time.Minute),
		"6h":         now.Add(-6 * time.Hour),
		"2d":         now.AddDate(0, 0, -2),
		"2026-12-30": time.Date(2026, 12, 30, 0, 0, 0, 0, time.Local),
	} {
		if got, err := parseSince(in, now); err != nil || !got.Equal(want) {
			t.Errorf("parseSince(%q) = %v, %v, want %v", in, got, err, want)
		}
	}
	for _, in := range []string{"yesterday", "-2d", "0d", "-5m", "d", "12/30"} {
		if got, err := parseSince(in, now); err == nil {
			t.Errorf("parseSince(%q) = %v, want an error", in, got)
		}
	}
}
