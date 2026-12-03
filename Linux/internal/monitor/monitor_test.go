package monitor

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestStatUnusualComm(t *testing.T) {
	f := strings.Fields("S 0 0 0 0 0 0 0 0 0 0 200 100 0 0 0 0 3 0 12345 0 10")
	r, e := ParseStat("7 (worker ) name) "+strings.Join(f, " "), 100)
	if e != nil || r.CPU != 3 || r.Threads != 3 || r.Start != "12345" || r.RSS != 10*uint64(os.Getpagesize()) {
		t.Fatalf("%+v %v", r, e)
	}
	if _, e = ParseStat("bad", 100); e == nil {
		t.Fatal("accepted invalid stat")
	}
}
func TestDeltasRejectReuseAndResets(t *testing.T) {
	now := time.Now()
	a := uint64(100)
	b := uint64(200)
	prev := Sample{Time: now, Raw: Raw{PID: 1, Start: "a", CPU: 1, Write: &a}}
	cur := Sample{Time: now.Add(time.Second), Raw: Raw{PID: 1, Start: "a", CPU: 3, Write: &b}}
	got := Delta(cur, prev)
	if *got.CPUPercent != 200 || *got.WriteRate != 100 {
		t.Fatalf("%+v", got)
	}
	cur.Start = "b"
	if Delta(cur, prev).CPUPercent != nil {
		t.Fatal("PID reuse produced delta")
	}
	cur.Start = "a"
	cur.Write = &a
	prev.Write = &b
	if Delta(cur, prev).WriteRate != nil {
		t.Fatal("counter reset underflow")
	}
}
func TestRuleSustainedCooldownRecovery(t *testing.T) {
	r := Rule{Name: "cpu", Threshold: 100, Hold: 10 * time.Second, Cooldown: time.Minute}
	now := time.Now()
	high := 150.
	low := 50.
	if r.Observe(now, &high) != nil || r.Observe(now.Add(9*time.Second), &high) != nil {
		t.Fatal("premature alert")
	}
	e := r.Observe(now.Add(10*time.Second), &high)
	if e == nil || e.State != "opened" {
		t.Fatal("missing open")
	}
	if r.Observe(now.Add(20*time.Second), &high) != nil {
		t.Fatal("cooldown ignored")
	}
	e = r.Observe(now.Add(70*time.Second), &high)
	if e == nil || e.State != "ongoing" {
		t.Fatal("missing repeat")
	}
	if r.Observe(now.Add(71*time.Second), nil) != nil {
		t.Fatal("missing is not recovery")
	}
	e = r.Observe(now.Add(72*time.Second), &low)
	if e == nil || e.State != "recovered" {
		t.Fatal("missing recovery")
	}
	if r.Observe(now.Add(73*time.Second), &low) != nil {
		t.Fatal("duplicate recovery")
	}
}
func TestMissingBreaksContinuity(t *testing.T) {
	r := Rule{Threshold: 1, Hold: 10 * time.Second}
	now := time.Now()
	v := 2.
	r.Observe(now, &v)
	r.Observe(now.Add(9*time.Second), nil)
	if r.Observe(now.Add(11*time.Second), &v) != nil {
		t.Fatal("missing interval counted")
	}
}
func TestOutputBudget(t *testing.T) {
	f, e := os.Create(filepath.Join(t.TempDir(), "output"))
	if e != nil {
		t.Fatal(e)
	}
	defer f.Close()
	budget := int64(1)
	if (Writer{f, &budget}).JSON(map[string]int{"v": 1}) == nil {
		t.Fatal("budget ignored")
	}
	st, _ := f.Stat()
	if st.Size() != 0 {
		t.Fatal("partial JSON")
	}
}
func TestLiveRead(t *testing.T) {
	r, e := Read("/proc", os.Getpid(), 100, true)
	if e != nil || r.RSS == 0 || r.Start == "" {
		t.Fatalf("%+v %v", r, e)
	}
}
