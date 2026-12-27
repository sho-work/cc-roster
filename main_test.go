package main

import (
	"bytes"
	"strings"
	"testing"
	"time"
)

func TestParseSince(t *testing.T) {
	now := time.Date(2026, 11, 20, 12, 0, 0, 0, time.Local)
	tests := map[string]time.Time{
		"7d":         time.Date(2026, 11, 13, 12, 0, 0, 0, time.Local),
		"2w":         time.Date(2026, 11, 6, 12, 0, 0, 0, time.Local),
		"36h":        now.Add(-36 * time.Hour),
		"90m":        now.Add(-90 * time.Minute),
		"2026-11-15": time.Date(2026, 11, 15, 0, 0, 0, 0, time.Local),
	}
	for in, want := range tests {
		got, err := parseSince(in, now)
		if err != nil || !got.Equal(want) {
			t.Errorf("parseSince(%q) = %v, %v; want %v", in, got, err, want)
		}
	}
	for _, bad := range []string{"", "x", "-1d", "d"} {
		if _, err := parseSince(bad, now); err == nil {
			t.Errorf("parseSince(%q) should fail", bad)
		}
	}
}

func TestRunEmpty(t *testing.T) {
	var out bytes.Buffer
	if err := run([]string{"list", "--claude-dir", t.TempDir(), "--no-color"}, &out, time.Now()); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "No running sessions") {
		t.Errorf("unexpected output: %q", out.String())
	}

	out.Reset()
	if err := run([]string{"--json", "--claude-dir", t.TempDir()}, &out, time.Now()); err != nil {
		t.Fatal(err)
	}
	if strings.TrimSpace(out.String()) != "[]" {
		t.Errorf("unexpected JSON: %q", out.String())
	}
}
