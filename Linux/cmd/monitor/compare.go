package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"html/template"
	"io"
	"os"
	"path/filepath"
	"sort"
	"time"
)

type weighted struct{ sum, seconds float64 }

func (w *weighted) add(v, seconds float64) {
	if seconds > 0 {
		w.sum += v * seconds
		w.seconds += seconds
	}
}
func (w weighted) mean() *float64 {
	if w.seconds == 0 {
		return nil
	}
	v := w.sum / w.seconds
	return &v
}

type runComparison struct {
	RSSSamples     int      `json:"rss_samples"`
	PSSSamples     int      `json:"pss_samples"`
	DeltaIdleRSS   *float64 `json:"delta_vs_idle_rss_mib,omitempty"`
	DeltaIdlePSS   *float64 `json:"delta_vs_idle_pss_mib,omitempty"`
	DeltaIdleWrite *float64 `json:"delta_vs_idle_write_bytes_per_second,omitempty"`

	Scene                  string                `json:"scene"`
	Settings               string                `json:"settings_key"`
	Samples                int                   `json:"samples"`
	First                  time.Time             `json:"first"`
	Last                   time.Time             `json:"last"`
	CPUMeasuredSeconds     float64               `json:"cpu_coverage_seconds"`
	CPUSeconds             float64               `json:"cpu_seconds_observed"`
	MeanCPU                *float64              `json:"mean_tree_cpu_percent,omitempty"`
	MeanSystemCPU          *float64              `json:"mean_system_cpu_percent,omitempty"`
	SystemCoverage         float64               `json:"system_coverage_seconds"`
	MeanSharedCPU          *float64              `json:"mean_shared_cpu_percent,omitempty"`
	MeanRSS                *float64              `json:"mean_tree_rss_sum_mib,omitempty"`
	MeanPSS                *float64              `json:"mean_tree_pss_sum_mib,omitempty"`
	WriteBytes             float64               `json:"write_bytes_observed"`
	WriteCoverage          float64               `json:"write_coverage_seconds"`
	MeanWriteRate          *float64              `json:"mean_write_bytes_per_second,omitempty"`
	MeanMonitorCPU         *float64              `json:"mean_monitor_cpu_percent,omitempty"`
	DeltaIdleCPU           *float64              `json:"delta_vs_idle_cpu_percentage_points,omitempty"`
	DeltaBaselineSystemCPU *float64              `json:"delta_vs_baseline_system_cpu_percentage_points,omitempty"`
	TraceAvailable         bool                  `json:"trace_available"`
	Captures               int                   `json:"successful_captures"`
	Failures               int                   `json:"failed_captures"`
	CPUPerCapture          *float64              `json:"observed_process_tree_cpu_seconds_per_capture,omitempty"`
	AllocPerCapture        *float64              `json:"process_alloc_bytes_per_capture_interval,omitempty"`
	Stages                 map[string]phaseStats `json:"phases,omitempty"`
	Warnings               []string              `json:"warnings"`
}
type phaseStats struct {
	Count int     `json:"count"`
	P50   float64 `json:"p50_ms"`
	P95   float64 `json:"p95_ms"`
	Max   float64 `json:"max_ms"`
}
type comparisonReport struct {
	Version  int             `json:"version"`
	Settings string          `json:"settings_key"`
	Runs     []runComparison `json:"runs"`
}

func loadRun(dir string) (runComparison, experimentMeta, error) {
	var r runComparison
	var meta experimentMeta
	b, e := os.ReadFile(filepath.Join(dir, "experiment.json"))
	if e != nil {
		return r, meta, e
	}
	if e = json.Unmarshal(b, &meta); e != nil {
		return r, meta, e
	}
	if meta.Version != 2 || meta.Settings == "" || meta.IntervalSeconds <= 0 {
		return r, meta, fmt.Errorf("invalid experiment metadata")
	}
	r.Scene = meta.Scene
	r.Settings = meta.Settings
	f, e := os.Open(filepath.Join(dir, "experiment-samples.jsonl"))
	if e != nil {
		return r, meta, e
	}
	defer f.Close()
	st, e := f.Stat()
	if e != nil {
		return r, meta, e
	}
	if st.Size() > 64<<20 {
		return r, meta, fmt.Errorf("sample file exceeds budget")
	}
	cpu, system, shared, rss, pss, writes, self := weighted{}, weighted{}, weighted{}, weighted{}, weighted{}, weighted{}, weighted{}
	d := json.NewDecoder(f)
	var last time.Time
	incomplete := false
	for {
		var s experimentSample
		e = d.Decode(&s)
		if e == io.EOF {
			break
		}
		if e != nil {
			return r, meta, e
		}
		if s.Version != 2 || s.Time.IsZero() {
			return r, meta, fmt.Errorf("invalid sample")
		}
		r.Samples++
		if r.First.IsZero() {
			r.First = s.Time
		}
		r.Last = s.Time
		// Memory is instantaneous, including the first (often only PSS) sample.
		if s.Tree != nil && s.TreeMissing == 0 {
			rss.add(float64(s.Tree.RSS)/1048576, 1)
			if s.Tree.PSS != nil {
				pss.add(float64(*s.Tree.PSS)/1048576, 1)
			}
		}
		dt := s.IntervalSeconds
		if last.IsZero() {
			last = s.Time
			continue
		}
		if !s.Time.After(last) {
			return r, meta, fmt.Errorf("non-monotonic sample time")
		}
		last = s.Time
		if dt <= 0 || dt > meta.IntervalSeconds*3 {
			incomplete = true
			continue
		}
		if s.SystemCPU != nil {
			system.add(*s.SystemCPU, dt)
		}
		if s.Shared != nil && s.Shared.CPUPercent != nil {
			shared.add(*s.Shared.CPUPercent, dt)
		}
		if s.Monitor.CPUPercent != nil {
			self.add(*s.Monitor.CPUPercent, dt)
		}
		if s.Tree != nil {
			g := s.Tree
			if g.Unmatched == 0 && g.Departed == 0 && g.Matched > 0 && s.TreeMissing == 0 {
				cpu.add(g.CPUPercent, dt)
				if g.IOComplete {
					writes.add(g.WriteRate, dt)
				}
			} else {
				incomplete = true
			}
		}
	}
	r.MeanCPU = cpu.mean()
	r.CPUMeasuredSeconds = cpu.seconds
	r.CPUSeconds = cpu.sum / 100
	r.MeanSystemCPU = system.mean()
	r.SystemCoverage = system.seconds
	r.MeanSharedCPU = shared.mean()
	r.RSSSamples = int(rss.seconds)
	r.PSSSamples = int(pss.seconds)
	r.MeanRSS = rss.mean()
	r.MeanPSS = pss.mean()
	r.MeanWriteRate = writes.mean()
	r.WriteBytes = writes.sum
	r.WriteCoverage = writes.seconds
	r.MeanMonitorCPU = self.mean()
	r.Warnings = []string{"差值是观测结果，不代表因果。请固定负载与设置并重复实验。", "树 RSS 会重复计算共享页；PSS 是低频采样。短命、退出前或重新挂接的进程可能漏计。", "共享进程 CPU 不计入 Daygo 总量，也会受到其它应用影响。"}
	if incomplete {
		r.Warnings = append(r.Warnings, "部分区间因成员变化、计数缺失或采样延迟而排除。")
	}
	if r.Samples < 2 {
		r.Warnings = append(r.Warnings, "样本不足，无法计算速率。")
	}
	return r, meta, nil
}

type traceEvent struct {
	Version    int       `json:"version"`
	Time       time.Time `json:"time"`
	PID        int       `json:"pid"`
	CaptureID  uint64    `json:"capture_id"`
	Phase      string    `json:"phase"`
	DurationMS float64   `json:"duration_ms"`
	Success    bool      `json:"success"`
	Alloc      *uint64   `json:"process_alloc_bytes_total"`
}

func addTrace(r *runComparison, meta experimentMeta, path string) error {
	if meta.PID == 0 {
		return nil
	}
	r.TraceAvailable = true
	f, e := os.Open(path)
	if e != nil {
		return e
	}
	defer f.Close()
	st, e := f.Stat()
	if e != nil {
		return e
	}
	if st.Size() > 64<<20 {
		return fmt.Errorf("trace exceeds budget")
	}
	d := json.NewDecoder(f)
	groups := map[string][]float64{}
	var first, last *traceEvent
	var closed bool
	seen, committed := map[uint64]bool{}, map[uint64]bool{}
	count := 0
	allowed := map[string]bool{"capture": true, "frame_committed": true, "bridge": true, "png_decode": true, "resize": true, "jpeg_encode": true, "file_sync": true, "publish": true, "db_begin": true, "db_commit": true}
	for {
		var e traceEvent
		err := d.Decode(&e)
		if err == io.EOF {
			break
		}
		if errors.Is(err, io.ErrUnexpectedEOF) {
			r.Warnings = append(r.Warnings, "诊断文件末尾不完整。")
			closed = false
			break
		}
		if err != nil {
			return err
		}
		count++
		if count > 100000 {
			return fmt.Errorf("too many trace events")
		}
		if e.PID != meta.PID {
			continue
		}
		if e.Version != 1 || e.Time.IsZero() {
			return fmt.Errorf("invalid trace event")
		}
		if e.Phase == "session_end" {
			closed = e.Success
			continue
		}
		if closed {
			return fmt.Errorf("trace contains data after completion")
		}
		if !allowed[e.Phase] || e.DurationMS < 0 {
			return fmt.Errorf("invalid trace event")
		}
		if e.Time.Before(r.First) || e.Time.After(r.Last) {
			continue
		}
		if e.Success {
			groups[e.Phase] = append(groups[e.Phase], e.DurationMS)
		}
		if e.Phase == "frame_committed" && e.Success {
			if committed[e.CaptureID] {
				return fmt.Errorf("duplicate committed frame")
			}
			committed[e.CaptureID] = true
			r.Captures++
		}
		if e.Phase == "capture" {
			if seen[e.CaptureID] {
				return fmt.Errorf("duplicate capture ID")
			}
			seen[e.CaptureID] = true
			if !e.Success {
				r.Failures++
			}
			copy := e
			if first == nil {
				first = &copy
			}
			last = &copy
		}
	}
	if !closed {
		r.Warnings = append(r.Warnings, "诊断会话没有正常结束标记；计数可能不完整，单位帧指标不输出。")
	}
	r.Stages = map[string]phaseStats{}
	for name, v := range groups {
		sort.Float64s(v)
		r.Stages[name] = phaseStats{len(v), v[(len(v)-1)/2], v[(95*len(v)+99)/100-1], v[len(v)-1]}
	}
	if closed && r.Captures > 0 && r.CPUMeasuredSeconds > 0 {
		v := r.CPUSeconds / float64(r.Captures)
		r.CPUPerCapture = &v
	}
	if closed && first != nil && last != nil && last.CaptureID > first.CaptureID && first.Alloc != nil && last.Alloc != nil && *last.Alloc >= *first.Alloc {
		v := float64(*last.Alloc-*first.Alloc) / float64(last.CaptureID-first.CaptureID)
		r.AllocPerCapture = &v
	}
	r.Warnings = append(r.Warnings, "单位帧 CPU 包含窗口内其它应用内工作；分配计数属于整个 Go 进程，不能归因于单个阶段。")
	return nil
}
func comparison(args []string) error {
	f := flag.NewFlagSet("compare", flag.ContinueOnError)
	out := f.String("out", "", "new output prefix (.json/.html)")
	trace := f.String("phases", "", "optional Daygo trace for these run windows")
	if e := f.Parse(args); e != nil {
		return e
	}
	if *out == "" || len(f.Args()) == 0 {
		return fmt.Errorf("usage: monitor compare -out PREFIX [-phases TRACE] RUN_DIR...")
	}
	result := comparisonReport{Version: 2}
	idle, baseline := weighted{}, weighted{}
	idleRSS, idlePSS, idleWrite := weighted{}, weighted{}, weighted{}
	seen := map[string]bool{}
	for _, dir := range f.Args() {
		abs, e := filepath.Abs(dir)
		if e != nil {
			return e
		}
		if seen[abs] {
			return fmt.Errorf("duplicate input run")
		}
		seen[abs] = true
		r, meta, e := loadRun(dir)
		if e != nil {
			return e
		}
		if result.Settings == "" {
			result.Settings = meta.Settings
		} else if result.Settings != meta.Settings {
			return fmt.Errorf("configuration labels differ; compare matching experiment settings")
		}
		if *trace != "" {
			if e = addTrace(&r, meta, *trace); e != nil {
				return e
			}
		}
		if r.Scene == "idle" && r.MeanCPU != nil {
			idle.add(*r.MeanCPU, r.CPUMeasuredSeconds)
		}
		if r.Scene == "idle" {
			if r.MeanRSS != nil {
				idleRSS.add(*r.MeanRSS, float64(r.RSSSamples))
			}
			if r.MeanPSS != nil {
				idlePSS.add(*r.MeanPSS, float64(r.PSSSamples))
			}
			if r.MeanWriteRate != nil {
				idleWrite.add(*r.MeanWriteRate, r.WriteCoverage)
			}
		}
		if r.Scene == "baseline" && r.MeanSystemCPU != nil {
			baseline.add(*r.MeanSystemCPU, r.SystemCoverage)
		}
		result.Runs = append(result.Runs, r)
	}
	for i := range result.Runs {
		r := &result.Runs[i]
		if a := idleRSS.mean(); a != nil && r.MeanRSS != nil {
			v := *r.MeanRSS - *a
			r.DeltaIdleRSS = &v
		}
		if a := idlePSS.mean(); a != nil && r.MeanPSS != nil {
			v := *r.MeanPSS - *a
			r.DeltaIdlePSS = &v
		}
		if a := idleWrite.mean(); a != nil && r.MeanWriteRate != nil {
			v := *r.MeanWriteRate - *a
			r.DeltaIdleWrite = &v
		}

		if a := idle.mean(); a != nil && r.MeanCPU != nil {
			v := *r.MeanCPU - *a
			r.DeltaIdleCPU = &v
		}
		if a := baseline.mean(); a != nil && r.MeanSystemCPU != nil {
			v := *r.MeanSystemCPU - *a
			r.DeltaBaselineSystemCPU = &v
		}
	}
	b, e := json.MarshalIndent(result, "", "  ")
	if e != nil {
		return e
	}
	j, e := os.OpenFile(*out+".json", os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if e != nil {
		return e
	}
	if _, e = j.Write(b); e != nil {
		j.Close()
		return e
	}
	if e = j.Close(); e != nil {
		return e
	}
	h, e := os.OpenFile(*out+".html", os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if e != nil {
		return e
	}
	defer h.Close()
	t, e := template.New("comparison").Funcs(template.FuncMap{"value": func(v *float64) string {
		if v == nil {
			return "—"
		}
		return fmt.Sprintf("%.2f", *v)
	}}).Parse(`<!doctype html><html lang="zh-CN"><meta charset="utf-8"><title>Daygo 资源对照</title><style>body{font:15px system-ui;margin:32px;background:#101827;color:#e2e8f0}table{border-collapse:collapse;width:100%}td,th{padding:10px;border-bottom:1px solid #334155;text-align:left}small{color:#a8b5c8}</style><h1>Daygo 资源开销对照</h1><p>配置：{{.Settings}}</p><p>CPU 100% = 一个逻辑核心；差值单位为百分点。场景由用户确认，程序不会自动切换录制或 AI。</p><table><tr><th>场景</th><th>CPU 有效秒</th><th>Daygo 树 CPU%</th><th>相对 idle</th><th>系统 CPU%</th><th>相对 baseline</th><th>共享进程 CPU%</th><th>RSS 求和 MiB</th><th>PSS MiB</th><th>写入 B/s</th><th>Monitor CPU%</th></tr>{{range .Runs}}<tr><td>{{.Scene}}</td><td>{{printf "%.1f" .CPUMeasuredSeconds}}</td><td>{{value .MeanCPU}}</td><td>{{value .DeltaIdleCPU}}</td><td>{{value .MeanSystemCPU}}</td><td>{{value .DeltaBaselineSystemCPU}}</td><td>{{value .MeanSharedCPU}}</td><td>{{value .MeanRSS}}</td><td>{{value .MeanPSS}}</td><td>{{value .MeanWriteRate}}</td><td>{{value .MeanMonitorCPU}}</td></tr>{{end}}</table>{{range .Runs}}<h2>{{.Scene}} · {{.First}} — {{.Last}}</h2><p>相对 idle：RSS {{value .DeltaIdleRSS}} MiB；PSS {{value .DeltaIdlePSS}} MiB；写入 {{value .DeltaIdleWrite}} B/s。</p>{{if .TraceAvailable}}<p>成功落库 {{.Captures}} / 失败尝试 {{.Failures}}；观察到的进程树 CPU 秒/成功帧 {{value .CPUPerCapture}}；进程分配字节/捕获间隔 {{value .AllocPerCapture}}</p>{{else}}<p>未接入捕获计时，无法推算捕获数量或单帧成本。</p>{{end}}<table><tr><th>成功阶段</th><th>样本</th><th>P50 ms</th><th>P95 ms</th><th>最大 ms</th></tr>{{range $name,$s:=.Stages}}<tr><td>{{$name}}</td><td>{{$s.Count}}</td><td>{{printf "%.2f" $s.P50}}</td><td>{{printf "%.2f" $s.P95}}</td><td>{{printf "%.2f" $s.Max}}</td></tr>{{end}}</table>{{range .Warnings}}<p><small>{{.}}</small></p>{{end}}{{end}}<p>共享进程和系统差值不能全部归因于 Daygo。无有效样本显示 —，不是零开销。</p></html>`)
	if e != nil {
		return e
	}
	return t.Execute(h, result)
}
