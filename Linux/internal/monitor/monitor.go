// Package monitor collects Linux process counters without reading activity data.
package monitor

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

type Raw struct {
	Parent      int      `json:"parent_pid"`
	PID         int      `json:"pid"`
	Start       string   `json:"start_ticks"`
	CPU         float64  `json:"cpu_seconds"`
	RSS         uint64   `json:"rss_bytes"`
	PSS         *uint64  `json:"pss_bytes,omitempty"`
	Read        *uint64  `json:"read_bytes,omitempty"`
	Write       *uint64  `json:"write_bytes,omitempty"`
	Threads     uint64   `json:"threads"`
	Unavailable []string `json:"unavailable,omitempty"`
}
type Sample struct {
	Version int       `json:"version"`
	Time    time.Time `json:"time"`
	Raw
	CPUPercent *float64 `json:"cpu_percent,omitempty"`
	ReadRate   *float64 `json:"read_bytes_per_second,omitempty"`
	WriteRate  *float64 `json:"write_bytes_per_second,omitempty"`
	MonitorRSS uint64   `json:"monitor_rss_bytes"`
}

// ParseStat uses the last ')' because a Linux comm may contain spaces and ')'.
func ParseStat(s string, hz float64) (Raw, error) {
	end := strings.LastIndex(s, ")")
	if end < 0 || hz <= 0 {
		return Raw{}, fmt.Errorf("invalid stat")
	}
	f := strings.Fields(s[end+1:])
	if len(f) < 22 {
		return Raw{}, fmt.Errorf("short stat")
	}
	get := func(i int) (uint64, error) { return strconv.ParseUint(f[i], 10, 64) }
	u, e := get(11)
	if e != nil {
		return Raw{}, e
	}
	v, e := get(12)
	if e != nil {
		return Raw{}, e
	}
	threads, e := get(17)
	if e != nil {
		return Raw{}, e
	}
	pages, e := get(21)
	if e != nil {
		return Raw{}, e
	}
	parent, e := get(1)
	if e != nil {
		return Raw{}, e
	}
	return Raw{Parent: int(parent), Start: f[19], CPU: float64(u+v) / hz, RSS: pages * uint64(os.Getpagesize()), Threads: threads}, nil
}
func counters(path string) (map[string]uint64, error) {
	file, e := os.Open(path)
	if e != nil {
		return nil, e
	}
	defer file.Close()
	m := map[string]uint64{}
	scan := bufio.NewScanner(file)
	for scan.Scan() {
		f := strings.Fields(scan.Text())
		if len(f) < 2 {
			continue
		}
		n, e := strconv.ParseUint(f[1], 10, 64)
		if e != nil {
			continue
		}
		if len(f) > 2 && f[2] == "kB" {
			n *= 1024
		}
		m[strings.TrimSuffix(f[0], ":")] = n
	}
	return m, scan.Err()
}
func Read(root string, pid int, hz float64, pss bool) (Raw, error) {
	dir := filepath.Join(root, strconv.Itoa(pid))
	b, e := os.ReadFile(filepath.Join(dir, "stat"))
	if e != nil {
		return Raw{}, e
	}
	r, e := ParseStat(string(b), hz)
	if e != nil {
		return r, e
	}
	r.PID = pid
	io, e := counters(filepath.Join(dir, "io"))
	if e == nil {
		if n, ok := io["read_bytes"]; ok {
			r.Read = &n
		}
		if n, ok := io["write_bytes"]; ok {
			r.Write = &n
		}
	} else {
		r.Unavailable = append(r.Unavailable, "process_io")
	}
	if pss {
		m, e := counters(filepath.Join(dir, "smaps_rollup"))
		if e == nil {
			if n, ok := m["Pss"]; ok {
				r.PSS = &n
			}
		}
		if r.PSS == nil {
			r.Unavailable = append(r.Unavailable, "pss")
		}
	}
	// Recheck identity after the multi-file snapshot to reject PID reuse.
	b, e = os.ReadFile(filepath.Join(dir, "stat"))
	if e != nil {
		return Raw{}, e
	}
	last, e := ParseStat(string(b), hz)
	if e != nil {
		return Raw{}, e
	}
	if last.Start != r.Start {
		return Raw{}, fmt.Errorf("process identity changed")
	}
	return r, nil
}
func Delta(current, previous Sample) Sample {
	dt := current.Time.Sub(previous.Time).Seconds()
	if dt <= 0 || current.Start != previous.Start || current.PID != previous.PID {
		return current
	}
	if current.CPU >= previous.CPU {
		v := (current.CPU - previous.CPU) / dt * 100
		current.CPUPercent = &v
	}
	rate := func(a, b *uint64) *float64 {
		if a == nil || b == nil || *a < *b {
			return nil
		}
		v := float64(*a-*b) / dt
		return &v
	}
	current.ReadRate = rate(current.Read, previous.Read)
	current.WriteRate = rate(current.Write, previous.Write)
	return current
}

type Event struct {
	Version   int       `json:"version"`
	Time      time.Time `json:"time"`
	Kind      string    `json:"kind"`
	State     string    `json:"state"`
	Value     float64   `json:"value"`
	Threshold float64   `json:"threshold"`
	Unit      string    `json:"unit"`
	Since     time.Time `json:"since"`
}
type Rule struct {
	Name, Unit     string
	Threshold      float64
	Hold, Cooldown time.Duration
	since, last    time.Time
	active         bool
}

// Missing data resets continuity; it is never interpreted as recovery or zero.
func (r *Rule) Observe(now time.Time, value *float64) *Event {
	if value == nil {
		r.since = time.Time{}
		return nil
	}
	if *value <= r.Threshold {
		r.since = time.Time{}
		if !r.active {
			return nil
		}
		r.active = false
		return &Event{1, now, r.Name, "recovered", *value, r.Threshold, r.Unit, now}
	}
	if r.since.IsZero() {
		r.since = now
	}
	if now.Sub(r.since) < r.Hold {
		return nil
	}
	if r.active && now.Sub(r.last) < r.Cooldown {
		return nil
	}
	state := "opened"
	if r.active {
		state = "ongoing"
	}
	r.active = true
	r.last = now
	return &Event{1, now, r.Name, state, *value, r.Threshold, r.Unit, r.since}
}

// Writer bounds total diagnostic output and fails visibly instead of truncating JSON.
type Writer struct {
	File      *os.File
	Remaining *int64
}

func (w Writer) JSON(v any) error {
	b, e := json.Marshal(v)
	if e != nil {
		return e
	}
	b = append(b, '\n')
	if int64(len(b)) > *w.Remaining {
		return fmt.Errorf("diagnostic output limit reached")
	}
	n, e := w.File.Write(b)
	*w.Remaining -= int64(n)
	return e
}
