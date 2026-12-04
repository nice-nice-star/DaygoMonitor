package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"math"
	"net"
	"net/http"
	"os"
	"sort"
	"time"
)

// phase input is emitted by an instrumented application; no inferred timing.
type phase struct {
	Version    int       `json:"version"`
	Time       time.Time `json:"time"`
	Name       string    `json:"phase"`
	DurationMS float64   `json:"duration_ms"`
}

func phases(args []string) error {
	f := flag.NewFlagSet("phases", flag.ContinueOnError)
	input := f.String("input", "", "instrumented phase JSONL")
	threshold := f.Float64("threshold-ms", 100, "record each phase exceeding this duration")
	out := f.String("out", "", "new summary JSON file")
	if e := f.Parse(args); e != nil {
		return e
	}
	if *input == "" || *out == "" || *threshold <= 0 || math.IsNaN(*threshold) || math.IsInf(*threshold, 0) {
		return fmt.Errorf("input, out and positive threshold required")
	}
	file, e := os.Open(*input)
	if e != nil {
		return e
	}
	defer file.Close()
	st, e := file.Stat()
	if e != nil {
		return e
	}
	if st.Size() > 64<<20 {
		return fmt.Errorf("phase input exceeds 64 MiB")
	}
	allowed := map[string]bool{"bridge": true, "png_decode": true, "resize": true, "jpeg_encode": true, "file_sync": true, "publish": true, "db_commit": true, "db_begin": true, "capture": true}
	groups := map[string][]float64{}
	events := []phase{}
	dec := json.NewDecoder(file)
	count := 0
	for {
		var p phase
		e = dec.Decode(&p)
		if e == io.EOF {
			break
		}
		if e != nil {
			return e
		}
		if p.Name == "session_end" || p.Name == "frame_committed" {
			continue
		}
		if p.Version != 1 || !allowed[p.Name] || p.Time.IsZero() || p.DurationMS < 0 {
			return fmt.Errorf("invalid phase sample")
		}
		count++
		if count > 100000 {
			return fmt.Errorf("phase input exceeds 100000 records")
		}
		groups[p.Name] = append(groups[p.Name], p.DurationMS)
		if p.DurationMS > *threshold {
			events = append(events, p)
		}
	}
	type stats struct {
		Count int     `json:"count"`
		P50   float64 `json:"p50_ms"`
		P95   float64 `json:"p95_ms"`
		Max   float64 `json:"max_ms"`
	}
	result := map[string]stats{}
	for name, v := range groups {
		sort.Float64s(v)
		result[name] = stats{len(v), v[(len(v)-1)/2], v[(95*len(v)+99)/100-1], v[len(v)-1]}
	}
	dest, e := os.OpenFile(*out, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if e != nil {
		return e
	}
	defer dest.Close()
	return json.NewEncoder(dest).Encode(map[string]any{"version": 1, "threshold_ms": *threshold, "phases": result, "slow_events": events})
}

// profile deliberately accepts only a local Unix socket. The target must opt in.
func profile(args []string) error {
	f := flag.NewFlagSet("profile", flag.ContinueOnError)
	socket := f.String("socket", "", "opt-in pprof HTTP Unix socket")
	kind := f.String("kind", "profile", "profile, allocs, or heap")
	seconds := f.Int("seconds", 30, "CPU or allocation delta window, 1..300")
	out := f.String("out", "", "new profile file")
	if e := f.Parse(args); e != nil {
		return e
	}
	if *socket == "" || *out == "" || *seconds < 1 || *seconds > 300 {
		return fmt.Errorf("socket, out and seconds 1..300 required")
	}
	if *kind != "profile" && *kind != "allocs" && *kind != "heap" {
		return fmt.Errorf("unsupported profile kind")
	}
	transport := &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "unix", *socket)
	}}
	defer transport.CloseIdleConnections()
	client := &http.Client{Transport: transport, Timeout: time.Duration(*seconds+10) * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return fmt.Errorf("redirect refused") }}
	url := "http://localhost/debug/pprof/" + *kind
	if *kind != "heap" {
		url += fmt.Sprintf("?seconds=%d", *seconds)
	}
	response, e := client.Get(url)
	if e != nil {
		return e
	}
	defer response.Body.Close()
	if response.StatusCode != 200 {
		return fmt.Errorf("profile endpoint returned HTTP %d", response.StatusCode)
	}
	file, e := os.OpenFile(*out, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if e != nil {
		return e
	}
	ok := false
	defer func() {
		file.Close()
		if !ok {
			os.Remove(*out)
		}
	}()
	n, e := io.Copy(file, io.LimitReader(response.Body, (64<<20)+1))
	if e != nil {
		return e
	}
	if n > 64<<20 {
		return fmt.Errorf("profile exceeds 64 MiB")
	}
	if e = file.Close(); e != nil {
		return e
	}
	ok = true
	return nil
}
