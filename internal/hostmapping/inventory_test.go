package hostmapping

import (
	"fmt"
	"strings"
	"testing"
	"time"
)

func TestSanitizeHardwareSerials(t *testing.T) {
	long := strings.Repeat("A", MaxHardwareSerialLength+1)
	got := SanitizeHardwareSerials([]string{
		"  MT2228T01816 ",
		"mt2228t01816", // same serial, different case: one entry
		"has,comma",
		"has;semicolon",
		"tab\tinside",
		"café", // non-ASCII
		"",
		"   ",
		long,
		"MT2536600EMJ",
	})
	want := []string{"MT2228T01816", "MT2536600EMJ"}
	if len(got) != len(want) {
		t.Fatalf("SanitizeHardwareSerials() = %q, want %q", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("SanitizeHardwareSerials() = %q, want %q", got, want)
		}
	}
}

func TestSanitizeHardwareSerialsCapsTheCount(t *testing.T) {
	in := make([]string, 0, MaxHardwareSerials+20)
	for i := 0; i < MaxHardwareSerials+20; i++ {
		in = append(in, fmt.Sprintf("S%04d", i))
	}
	got := SanitizeHardwareSerials(in)
	if len(got) != MaxHardwareSerials {
		t.Fatalf("len = %d, want the cap %d", len(got), MaxHardwareSerials)
	}
	if got[0] != "S0000" {
		t.Fatalf("first = %q, want the deterministic head of the sorted list", got[0])
	}
}

func TestScanRecordRoundTrip(t *testing.T) {
	at := time.Date(2026, time.December, 11, 10, 30, 0, 0, time.UTC)
	raw := FormatScanRecord(at, "0123456789ab")
	record, ok := ParseScanRecord(raw)
	if !ok {
		t.Fatalf("ParseScanRecord(%q) failed", raw)
	}
	if !record.At.Equal(at) {
		t.Fatalf("At = %v, want %v", record.At, at)
	}
	if record.Inputs != "0123456789ab" {
		t.Fatalf("Inputs = %q, want the stored fingerprint", record.Inputs)
	}
}

func TestParseScanRecordRejectsMalformedValues(t *testing.T) {
	for _, raw := range []string{
		"",
		"v2;at=2026-12-11T10:30:00Z;in=abc",
		"v1;at=not-a-time;in=abc",
		"v1;at=2026-12-11T10:30:00Z",
		"v1;at=2026-12-11T10:30:00Z;in=",
		"v1;in=abc;at=2026-12-11T10:30:00Z",
		"v1;at=2026-12-11T10:30:00Z;in=abc;extra=1",
		"garbage",
	} {
		if _, ok := ParseScanRecord(raw); ok {
			t.Errorf("ParseScanRecord(%q) accepted a malformed value", raw)
		}
	}
}
