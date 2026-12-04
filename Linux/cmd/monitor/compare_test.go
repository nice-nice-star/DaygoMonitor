package main

import (
	"encoding/json"
	m "monitor/linux/internal/monitor"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestExperimentComparisonWeightsAndRejectsSettings(t *testing.T) {
	root := t.TempDir()
	makeRun := func(name, scene, settings string, cpu float64) string {
		d := filepath.Join(root, name)
		os.Mkdir(d, 0700)
		meta := experimentMeta{Version: 2, Scene: scene, Settings: settings, IntervalSeconds: 1}
		b, _ := json.Marshal(meta)
		os.WriteFile(filepath.Join(d, "experiment.json"), b, 0600)
		f, _ := os.Create(filepath.Join(d, "experiment-samples.jsonl"))
		defer f.Close()
		enc := json.NewEncoder(f)
		for i := 0; i < 3; i++ {
			s := experimentSample{Version: 2, Time: time.Unix(int64(i), 0), Tree: &m.Group{Members: 1, Matched: 1, IOComplete: true, CPUPercent: cpu, RSS: 1048576}}
			if i > 0 {
				s.IntervalSeconds = 1
			}
			enc.Encode(s)
		}
		return d
	}
	idle := makeRun("idle", "idle", "a", 10)
	rec := makeRun("recording", "recording", "a", 30)
	if err := comparison([]string{"-out", filepath.Join(root, "result"), idle, rec}); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(filepath.Join(root, "result.json"))
	var result comparisonReport
	json.Unmarshal(b, &result)
	if result.Runs[1].MeanCPU == nil || *result.Runs[1].MeanCPU != 30 || result.Runs[1].CPUSeconds != .6 || *result.Runs[1].DeltaIdleCPU != 20 {
		t.Fatalf("%s", b)
	}
	bad := makeRun("bad", "recording", "b", 30)
	if comparison([]string{"-out", filepath.Join(root, "badresult"), idle, bad}) == nil {
		t.Fatal("mixed settings accepted")
	}
}
func TestTraceUsesCommittedFramesAndWindow(t *testing.T) {
	path := filepath.Join(t.TempDir(), "trace.jsonl")
	f, _ := os.Create(path)
	enc := json.NewEncoder(f)
	a, b := uint64(100), uint64(300)
	for _, e := range []traceEvent{{Version: 1, Time: time.Unix(2, 0), PID: 7, CaptureID: 1, Phase: "frame_committed", Success: true}, {Version: 1, Time: time.Unix(2, 0), PID: 7, CaptureID: 1, Phase: "capture", Success: true, Alloc: &a}, {Version: 1, Time: time.Unix(3, 0), PID: 7, CaptureID: 2, Phase: "capture", Success: false, Alloc: &b}, {Version: 1, Time: time.Unix(9, 0), PID: 7, Phase: "session_end", Success: true}} {
		enc.Encode(e)
	}
	f.Close()
	r := runComparison{First: time.Unix(1, 0), Last: time.Unix(4, 0), CPUSeconds: 2, CPUMeasuredSeconds: 3}
	if err := addTrace(&r, experimentMeta{PID: 7}, path); err != nil {
		t.Fatal(err)
	}
	if r.Captures != 1 || r.Failures != 1 || *r.CPUPerCapture != 2 || *r.AllocPerCapture != 200 {
		t.Fatalf("%+v", r)
	}
}

func TestIncompleteTraceSuppressesPerCaptureCosts(t *testing.T) {
	path := filepath.Join(t.TempDir(), "trace")
	data := `{"version":1,"time":"1970-01-01T00:00:02Z","pid":7,"capture_id":1,"phase":"frame_committed","success":true}`
	if err := os.WriteFile(path, []byte(data), 0600); err != nil {
		t.Fatal(err)
	}
	r := runComparison{First: time.Unix(1, 0), Last: time.Unix(4, 0), CPUSeconds: 2, CPUMeasuredSeconds: 3}
	if err := addTrace(&r, experimentMeta{PID: 7}, path); err != nil {
		t.Fatal(err)
	}
	if r.Captures != 1 || r.CPUPerCapture != nil || r.AllocPerCapture != nil {
		t.Fatalf("%+v", r)
	}
}
