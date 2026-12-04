package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	m "monitor/linux/internal/monitor"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"
)

type experimentMeta struct {
	Version         int       `json:"version"`
	Scene           string    `json:"scene"`
	Settings        string    `json:"settings_key"`
	PID             int       `json:"pid"`
	Start           string    `json:"start_ticks"`
	WatchPID        int       `json:"shared_pid"`
	WatchStart      string    `json:"shared_start_ticks"`
	IntervalSeconds float64   `json:"interval_seconds"`
	StartTime       time.Time `json:"started"`
}
type experimentSample struct {
	Version           int               `json:"version"`
	Time              time.Time         `json:"time"`
	IntervalSeconds   float64           `json:"interval_seconds"`
	SystemCPU         *float64          `json:"system_cpu_percent,omitempty"`
	Tree              *m.Group          `json:"daygo_tree,omitempty"`
	TreeMissing       int               `json:"tree_missing"`
	Processes         []m.Sample        `json:"processes,omitempty"`
	Shared            *m.Sample         `json:"shared_process,omitempty"`
	SharedUnavailable bool              `json:"shared_unavailable"`
	Monitor           m.Sample          `json:"monitor"`
	SystemContext     map[string]string `json:"system_context,omitempty"`
}

func experiment(args []string) (ret error) {
	f := flag.NewFlagSet("experiment", flag.ContinueOnError)
	scene := f.String("scene", "", "baseline, idle, recording, analysis, playback")
	settings := f.String("settings", "", "shared configuration label, e.g. 1080p-10s-v1")
	pid := f.Int("pid", 0, "Daygo root PID; omit for baseline")
	watch := f.Int("watch-pid", 0, "optional shared process, reported separately")
	interval := f.Duration("interval", time.Second, "sampling interval")
	duration := f.Duration("duration", 10*time.Minute, "duration, 0 until interrupted")
	out := f.String("out", "", "new run directory")
	if e := f.Parse(args); e != nil {
		return e
	}
	if !map[string]bool{"baseline": true, "idle": true, "recording": true, "analysis": true, "playback": true}[*scene] {
		return fmt.Errorf("invalid scene")
	}
	if *settings == "" || len(*settings) > 80 || strings.ContainsAny(*settings, "\n\r\t") {
		return fmt.Errorf("provide a short non-sensitive -settings label")
	}
	if (*scene == "baseline" && *pid != 0) || (*scene != "baseline" && *pid <= 0) || *watch < 0 || (*pid > 0 && *watch == *pid) || *interval < 100*time.Millisecond || *duration < 0 {
		return fmt.Errorf("invalid PID, duration or interval")
	}
	b, e := exec.Command("getconf", "CLK_TCK").Output()
	if e != nil {
		return e
	}
	ticks, e := strconv.Atoi(strings.TrimSpace(string(b)))
	if e != nil || ticks <= 0 {
		return fmt.Errorf("invalid clock tick frequency")
	}
	hz := float64(ticks)
	meta := experimentMeta{Version: 2, Scene: *scene, Settings: *settings, PID: *pid, WatchPID: *watch, IntervalSeconds: interval.Seconds(), StartTime: time.Now().UTC()}
	if *pid > 0 {
		r, e := m.Read("/proc", *pid, hz, false)
		if e != nil {
			return e
		}
		meta.Start = r.Start
	}
	if *watch > 0 {
		r, e := m.Read("/proc", *watch, hz, false)
		if e != nil {
			return e
		}
		meta.WatchStart = r.Start
	}
	if *out == "" {
		*out = filepath.Join("runs", *scene+"-"+time.Now().UTC().Format("20060102T150405.000000000Z"))
	}
	if e = os.MkdirAll(filepath.Dir(*out), 0700); e != nil {
		return e
	}
	if e = os.Mkdir(*out, 0700); e != nil {
		return e
	}
	b, _ = json.MarshalIndent(meta, "", "  ")
	if e = os.WriteFile(filepath.Join(*out, "experiment.json"), b, 0600); e != nil {
		return e
	}
	file, e := os.OpenFile(filepath.Join(*out, "experiment-samples.jsonl"), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if e != nil {
		return e
	}
	defer file.Close()
	budget := int64(64 << 20)
	writer := m.Writer{File: file, Remaining: &budget}
	eventFile, e := os.OpenFile(filepath.Join(*out, "events.jsonl"), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if e != nil {
		return e
	}
	defer eventFile.Close()
	events := m.Writer{File: eventFile, Remaining: &budget}
	defer func() {
		if err := comparison([]string{"-out", filepath.Join(*out, "comparison"), *out}); ret == nil {
			ret = err
		}
		fmt.Fprintln(os.Stderr, "experiment:", *out)
	}()
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if *duration > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, *duration)
		defer cancel()
	}
	timer := time.NewTicker(*interval)
	defer timer.Stop()
	var prev experimentSample
	var prevSystem float64
	var prevSystemOK bool
	var lastPSS time.Time
	rules := []m.Rule{{Name: "tree_cpu_high", Unit: "percent", Threshold: 50, Hold: time.Second, Cooldown: 30 * time.Second}, {Name: "tree_rss_high", Unit: "bytes", Threshold: 256 * 1048576, Hold: time.Second, Cooldown: 30 * time.Second}, {Name: "tree_write_high", Unit: "bytes/s", Threshold: .25 * 1048576, Hold: time.Second, Cooldown: 30 * time.Second}}
	for {
		now := time.Now()
		s := experimentSample{Version: 2, Time: now}
		pss := lastPSS.IsZero() || now.Sub(lastPSS) >= 15*time.Second
		if pss {
			lastPSS = now
		}
		if !prev.Time.IsZero() {
			s.IntervalSeconds = now.Sub(prev.Time).Seconds()
		}
		busy, err := m.SystemCPU("/proc", hz)
		if err == nil && prevSystemOK && s.IntervalSeconds > 0 && busy >= prevSystem {
			v := (busy - prevSystem) / s.IntervalSeconds * 100
			s.SystemCPU = &v
		}
		prevSystem = busy
		prevSystemOK = err == nil
		if *pid > 0 {
			root, err := m.Read("/proc", *pid, hz, false)
			if err != nil || root.Start != meta.Start {
				if e := events.JSON(m.Event{Version: 1, Time: now, Kind: "target_unavailable_or_reused", State: "opened", Since: now}); e != nil {
					return e
				}
				return fmt.Errorf("target exited, was reused, or became unavailable; experiment ended")
			}
			rows, missing, err := m.ReadTree("/proc", *pid, hz, pss)
			if err != nil {
				return err
			}
			s.TreeMissing = missing
			foundRoot := false
			for _, r := range rows {
				if r.PID == *pid && r.Start == meta.Start {
					foundRoot = true
				}
				s.Processes = append(s.Processes, m.Sample{Version: 1, Time: now, Raw: r})
			}
			if !foundRoot {
				return fmt.Errorf("target changed during tree snapshot")
			}
			g := m.SummarizeGroup(s.Processes, prev.Processes)
			s.Tree = &g
			var cpuValue, writeValue *float64
			var rssValue *float64
			if missing == 0 {
				v := float64(g.RSS)
				rssValue = &v
			}
			if g.Unmatched == 0 && g.Departed == 0 && g.Matched > 0 && missing == 0 {
				cpuValue = &g.CPUPercent
				if g.IOComplete {
					writeValue = &g.WriteRate
				}
			}
			for i, v := range []*float64{cpuValue, rssValue, writeValue} {
				if event := rules[i].Observe(now, v); event != nil {
					if e = events.JSON(event); e != nil {
						return e
					}
				}
			}
		}
		if *watch > 0 {
			raw, err := m.Read("/proc", *watch, hz, pss)
			if err != nil || raw.Start != meta.WatchStart {
				s.SharedUnavailable = true
			} else {
				for _, p := range s.Processes {
					if p.PID == *watch {
						return fmt.Errorf("shared PID is in the Daygo tree; choose a separate process")
					}
				}
				v := m.Sample{Version: 1, Time: now, Raw: raw}
				if prev.Shared != nil {
					v = m.Delta(v, *prev.Shared)
				}
				s.Shared = &v
			}
		}
		if raw, e := m.Read("/proc", os.Getpid(), hz, false); e == nil {
			s.Monitor = m.Delta(m.Sample{Version: 1, Time: now, Raw: raw}, prev.Monitor)
		}
		if pss {
			s.SystemContext = map[string]string{}
			for _, key := range []string{"pressure/cpu", "pressure/memory", "pressure/io", "diskstats", "meminfo"} {
				if b, e := os.ReadFile(filepath.Join("/proc", key)); e == nil {
					s.SystemContext[key] = string(b)
				}
			}
		}
		if e = writer.JSON(s); e != nil {
			return e
		}
		prev = s
		select {
		case <-ctx.Done():
			return nil
		case <-timer.C:
		}
	}
}
