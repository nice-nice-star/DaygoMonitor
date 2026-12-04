// monitor is a local, opt-in Linux diagnostics collector.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"html/template"
	"io"
	"math"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	m "monitor/linux/internal/monitor"
)

func main() {
	if e := run(); e != nil && !errors.Is(e, flag.ErrHelp) {
		fmt.Fprintln(os.Stderr, "monitor:", e)
		os.Exit(1)
	}
}
func run() error {
	if len(os.Args) < 2 {
		return fmt.Errorf("usage: monitor collect | report | experiment | compare | phases | profile (use -h for options)")
	}
	switch os.Args[1] {
	case "experiment":
		return experiment(os.Args[2:])
	case "compare":
		return comparison(os.Args[2:])
	case "phases":
		return phases(os.Args[2:])
	case "profile":
		return profile(os.Args[2:])
	case "collect":
		return collect(os.Args[2:])
	case "report":
		f := flag.NewFlagSet("report", flag.ContinueOnError)
		dir := f.String("dir", "", "run directory")
		if e := f.Parse(os.Args[2:]); e != nil {
			return e
		}
		return report(*dir)
	default:
		return fmt.Errorf("unknown command")
	}
}
func collect(args []string) (ret error) {
	f := flag.NewFlagSet("collect", flag.ContinueOnError)
	pid := f.Int("pid", 0, "target PID")
	name := f.String("name", "", "exact /proc comm name; must match one process")
	out := f.String("out", "", "new output directory (must not exist)")
	interval := f.Duration("interval", time.Second, "sampling interval (minimum 100ms)")
	duration := f.Duration("duration", 10*time.Minute, "run duration; 0 until interrupted")
	hold := f.Duration("hold", time.Second, "continuous breach before alert")
	cooldown := f.Duration("cooldown", 30*time.Second, "repeat alert interval")
	cpu := f.Float64("cpu", 50, "CPU threshold percent; 100 = one core")
	rss := f.Float64("rss-mib", 256, "RSS threshold MiB")
	writes := f.Float64("write-mib-s", 0.25, "physical write rate threshold MiB/s")
	limit := f.Int64("max-mib", 64, "combined JSONL output budget MiB")
	if e := f.Parse(args); e != nil {
		return e
	}
	if math.IsNaN(*cpu) || math.IsInf(*cpu, 0) || math.IsNaN(*rss) || math.IsInf(*rss, 0) || math.IsNaN(*writes) || math.IsInf(*writes, 0) {
		return fmt.Errorf("thresholds must be finite")
	}
	if (*pid > 0) == (*name != "") {
		return fmt.Errorf("specify exactly one of -pid or -name")
	}
	if *interval < 100*time.Millisecond || *duration < 0 || *hold < 0 || *cooldown <= 0 || *cpu <= 0 || *rss <= 0 || *writes <= 0 || *limit < 1 || *limit > 1024 {
		return fmt.Errorf("invalid interval, duration, threshold or budget")
	}
	if *name != "" {
		entries, e := os.ReadDir("/proc")
		if e != nil {
			return e
		}
		matches := []int{}
		for _, entry := range entries {
			n, e := strconv.Atoi(entry.Name())
			if e != nil {
				continue
			}
			b, e := os.ReadFile(filepath.Join("/proc", entry.Name(), "comm"))
			if e == nil && strings.TrimSpace(string(b)) == *name {
				matches = append(matches, n)
			}
		}
		if len(matches) != 1 {
			return fmt.Errorf("name matched %d processes; use -pid", len(matches))
		}
		*pid = matches[0]
	}
	b, e := exec.Command("getconf", "CLK_TCK").Output()
	if e != nil {
		return fmt.Errorf("read clock tick frequency: %w", e)
	}
	hz, e := strconv.ParseFloat(strings.TrimSpace(string(b)), 64)
	if e != nil || hz <= 0 {
		return fmt.Errorf("invalid clock tick frequency")
	}
	first, e := m.Read("/proc", *pid, hz, true)
	if e != nil {
		return fmt.Errorf("read target: %w", e)
	}
	if *out == "" {
		*out = filepath.Join("runs", time.Now().UTC().Format("20060102T150405.000000000Z"))
	}
	if e = os.MkdirAll(filepath.Dir(*out), 0700); e != nil {
		return e
	}
	if e = os.Mkdir(*out, 0700); e != nil {
		return e
	}
	remaining := *limit << 20
	open := func(name string) (m.Writer, error) {
		file, e := os.OpenFile(filepath.Join(*out, name), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
		return m.Writer{File: file, Remaining: &remaining}, e
	}
	samples, e := open("samples.jsonl")
	if e != nil {
		return e
	}
	defer samples.File.Close()
	events, e := open("events.jsonl")
	if e != nil {
		return e
	}
	defer events.File.Close()
	system, e := open("system.jsonl")
	if e != nil {
		return e
	}
	defer system.File.Close()
	metadata := map[string]any{"version": 1, "pid": *pid, "start_ticks": first.Start, "interval": interval.String(), "hold": hold.String(), "cooldown": cooldown.String(), "cpu_percent": *cpu, "rss_mib": *rss, "write_mib_s": *writes, "cpu_basis": "100 percent = one logical core", "pss_every": "15s", "started": time.Now().UTC()}
	data, _ := json.MarshalIndent(metadata, "", "  ")
	if e = os.WriteFile(filepath.Join(*out, "metadata.json"), data, 0600); e != nil {
		return e
	}
	defer func() {
		if e := report(*out); ret == nil {
			ret = e
		}
		fmt.Fprintln(os.Stderr, "diagnostics:", *out)
	}()
	rules := []m.Rule{{Name: "cpu_high", Unit: "percent", Threshold: *cpu, Hold: *hold, Cooldown: *cooldown}, {Name: "rss_high", Unit: "bytes", Threshold: *rss * 1048576, Hold: *hold, Cooldown: *cooldown}, {Name: "write_high", Unit: "bytes/s", Threshold: *writes * 1048576, Hold: *hold, Cooldown: *cooldown}}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if *duration > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, *duration)
		defer cancel()
	}
	tick := time.NewTicker(*interval)
	defer tick.Stop()
	var previous m.Sample
	var lastPSS time.Time
	for {
		now := time.Now()
		wantPSS := lastPSS.IsZero() || now.Sub(lastPSS) >= 15*time.Second
		raw, e := m.Read("/proc", *pid, hz, wantPSS)
		if e != nil || raw.Start != first.Start {
			kind := "process_unavailable"
			if errors.Is(e, os.ErrNotExist) {
				kind = "process_exited"
			} else if e == nil {
				kind = "pid_reused"
			}
			if err := events.JSON(m.Event{Version: 1, Time: now.UTC(), Kind: kind, State: "opened", Since: now.UTC()}); err != nil {
				return err
			}
			if kind == "process_unavailable" {
				return fmt.Errorf("target sampling became unavailable")
			}
			return nil
		}
		if wantPSS {
			lastPSS = now
		}
		sample := m.Sample{Version: 1, Time: now, Raw: raw}
		if !previous.Time.IsZero() {
			sample = m.Delta(sample, previous)
		}
		self, err := m.Read("/proc", os.Getpid(), hz, false)
		if err == nil {
			sample.MonitorRSS = self.RSS
		}
		if e = samples.JSON(sample); e != nil {
			return e
		}
		rv := float64(raw.RSS)
		values := []*float64{sample.CPUPercent, &rv, sample.WriteRate}
		for i := range rules {
			if event := rules[i].Observe(now, values[i]); event != nil {
				if e = events.JSON(event); e != nil {
					return e
				}
			}
		}
		// System counters are context, not attribution to the target process.
		if wantPSS {
			snapshot := map[string]any{"version": 1, "time": now.UTC()}
			for _, key := range []string{"pressure/cpu", "pressure/memory", "pressure/io", "diskstats"} {
				b, e := os.ReadFile(filepath.Join("/proc", key))
				if e == nil {
					snapshot[key] = string(b)
				} else {
					snapshot[key] = nil
				}
			}
			if e = system.JSON(snapshot); e != nil {
				return e
			}
		}
		previous = sample
		select {
		case <-ctx.Done():
			return nil
		case <-tick.C:
		}
	}
}

type summary struct {
	Samples, Events int
	PeakCPU         float64
	PeakRSS         float64
	PeakWrite       float64
	First, Last     time.Time
	Recent          []m.Event
	Points          string
}

func report(dir string) error {
	if dir == "" {
		return fmt.Errorf("-dir required")
	}
	file, e := os.Open(filepath.Join(dir, "samples.jsonl"))
	if e != nil {
		return e
	}
	defer file.Close()
	var s summary
	dec := json.NewDecoder(file)
	buckets := [300]float64{}
	counts := [300]int{}
	// A bounded two-pass report avoids keeping all samples in memory.
	for {
		var v m.Sample
		e = dec.Decode(&v)
		if e == io.EOF {
			break
		}
		if e != nil {
			return e
		}
		s.Samples++
		if s.First.IsZero() {
			s.First = v.Time
		}
		s.Last = v.Time
		if v.CPUPercent != nil {
			s.PeakCPU = max(s.PeakCPU, *v.CPUPercent)
		}
		s.PeakRSS = max(s.PeakRSS, float64(v.RSS)/1048576)
		if v.WriteRate != nil {
			s.PeakWrite = max(s.PeakWrite, *v.WriteRate/1048576)
		}
	}
	if _, e = file.Seek(0, 0); e != nil {
		return e
	}
	dec = json.NewDecoder(file)
	for {
		var v m.Sample
		e = dec.Decode(&v)
		if e == io.EOF {
			break
		}
		if e != nil {
			return e
		}
		if v.CPUPercent == nil {
			continue
		}
		i := 0
		if span := s.Last.Sub(s.First).Seconds(); span > 0 {
			i = int(v.Time.Sub(s.First).Seconds() / span * 299)
		}
		i = max(0, min(299, i))
		buckets[i] = max(buckets[i], *v.CPUPercent)
		counts[i]++
	}
	var points []string
	for i, v := range buckets {
		if counts[i] > 0 {
			points = append(points, fmt.Sprintf("%.1f,%.1f", float64(i)*3, 190-v/max(1, s.PeakCPU)*180))
		}
	}
	s.Points = strings.Join(points, " ")
	ef, e := os.Open(filepath.Join(dir, "events.jsonl"))
	if e != nil {
		return e
	}
	defer ef.Close()
	dec = json.NewDecoder(ef)
	for {
		var event m.Event
		e = dec.Decode(&event)
		if e == io.EOF {
			break
		}
		if e != nil {
			return e
		}
		s.Events++
		s.Recent = append(s.Recent, event)
		if len(s.Recent) > 200 {
			s.Recent = s.Recent[1:]
		}
	}
	t, e := template.New("report").Parse(`<!doctype html><html lang="zh-CN"><meta charset="utf-8"><title>Monitor 运行报告</title><style>body{font:16px system-ui;max-width:1000px;margin:40px auto;padding:20px;background:#101827;color:#e2e8f0}table{border-collapse:collapse;width:100%}td,th{padding:10px;border-bottom:1px solid #334155;text-align:left}svg{width:100%;background:#172237}small{color:#a8b5c8}</style><h1>Linux Monitor 运行报告</h1><p>{{.First}} — {{.Last}}</p><p>{{.Samples}} 个样本 · {{.Events}} 条事件</p><p>CPU 峰值 {{printf "%.1f" .PeakCPU}}% · RSS 峰值 {{printf "%.1f" .PeakRSS}} MiB · 写入速率峰值 {{printf "%.2f" .PeakWrite}} MiB/s</p><h2>CPU 时间曲线</h2><small>横轴为运行时间；纵轴从 0 到 CPU 峰值。每桶显示峰值，最多 300 桶；100% 表示一个逻辑核心。</small><svg viewBox="0 0 900 200"><polyline points="{{.Points}}" fill="none" stroke="#38bdf8" stroke-width="2"/></svg><h2>最近 200 条异常与恢复记录</h2><table><tr><th>时间</th><th>类型</th><th>状态</th><th>观测值 / 阈值</th></tr>{{range .Recent}}<tr><td>{{.Time}}</td><td>{{.Kind}}</td><td>{{.State}}</td><td>{{printf "%.2f" .Value}} / {{printf "%.2f" .Threshold}} {{.Unit}}</td></tr>{{end}}</table><p>阈值异常是排查线索，不代表故障或因果判断。RSS 不等于分配量，写入速率不等于磁盘延迟。阶段延迟和 Go 分配需额外埋点或 profile。</p></html>`)
	if e != nil {
		return e
	}
	out, e := os.OpenFile(filepath.Join(dir, "report.html"), os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0600)
	if e != nil {
		return e
	}
	if e = t.Execute(out, s); e != nil {
		out.Close()
		return e
	}
	return out.Close()
}
