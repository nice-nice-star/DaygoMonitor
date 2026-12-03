package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

func TestPhasesSummarizeAndRecordSlowCalls(t *testing.T) {
	dir := t.TempDir()
	input := filepath.Join(dir, "phases.jsonl")
	out := filepath.Join(dir, "summary.json")
	if e := os.WriteFile(input, []byte("{\"version\":1,\"time\":\"2026-01-01T00:00:00Z\",\"phase\":\"file_sync\",\"duration_ms\":20}\n{\"version\":1,\"time\":\"2026-01-01T00:00:01Z\",\"phase\":\"file_sync\",\"duration_ms\":150}\n"), 0600); e != nil {
		t.Fatal(e)
	}
	if e := phases([]string{"-input", input, "-out", out}); e != nil {
		t.Fatal(e)
	}
	b, _ := os.ReadFile(out)
	var result struct {
		Slow   []phase `json:"slow_events"`
		Phases map[string]struct {
			P95 float64 `json:"p95_ms"`
		} `json:"phases"`
	}
	if e := json.Unmarshal(b, &result); e != nil {
		t.Fatal(e)
	}
	if len(result.Slow) != 1 || result.Phases["file_sync"].P95 != 150 {
		t.Fatalf("%s", b)
	}
	if e := phases([]string{"-input", input, "-out", out}); e == nil {
		t.Fatal("overwrote evidence")
	}
}
func TestProfileRejectsBadInput(t *testing.T) {
	if profile([]string{"-socket", "/tmp/nonexistent", "-out", "unused", "-kind", "cmdline"}) == nil {
		t.Fatal("accepted sensitive endpoint")
	}
}
func TestReportEmptyRun(t *testing.T) {
	dir := t.TempDir()
	for _, name := range []string{"samples.jsonl", "events.jsonl"} {
		if e := os.WriteFile(filepath.Join(dir, name), nil, 0600); e != nil {
			t.Fatal(e)
		}
	}
	if e := report(dir); e != nil {
		t.Fatal(e)
	}
}
