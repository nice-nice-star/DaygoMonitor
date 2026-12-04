package monitor

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
)

type Group struct {
	Departed   int     `json:"departed_or_reused_members"`
	Members    int     `json:"members"`
	Matched    int     `json:"matched_intervals"`
	Unmatched  int     `json:"new_or_reused_members"`
	RSS        uint64  `json:"rss_sum_bytes"`
	PSS        *uint64 `json:"pss_sum_bytes,omitempty"`
	CPUPercent float64 `json:"cpu_percent_observed"`
	ReadRate   float64 `json:"read_bytes_per_second_observed"`
	WriteRate  float64 `json:"write_bytes_per_second_observed"`
	IOComplete bool    `json:"io_complete"`
}

func Descendants(all map[int]Raw, root int) []int {
	selected := map[int]bool{root: true}
	for change := true; change; {
		change = false
		for id, r := range all {
			if !selected[id] && selected[r.Parent] {
				selected[id] = true
				change = true
			}
		}
	}
	ids := []int{}
	for id := range selected {
		if _, ok := all[id]; ok {
			ids = append(ids, id)
		}
	}
	sort.Ints(ids)
	return ids
}
func ReadTree(root string, pid int, hz float64, pss bool) ([]Raw, int, error) {
	entries, e := os.ReadDir(root)
	if e != nil {
		return nil, 0, e
	}
	all := map[int]Raw{}
	for _, entry := range entries {
		id, e := strconv.Atoi(entry.Name())
		if e != nil {
			continue
		}
		b, e := os.ReadFile(filepath.Join(root, entry.Name(), "stat"))
		if e != nil {
			continue
		}
		r, e := ParseStat(string(b), hz)
		if e == nil {
			r.PID = id
			all[id] = r
		}
	}
	if _, ok := all[pid]; !ok {
		return nil, 0, fmt.Errorf("root unavailable")
	}
	var rows []Raw
	missing := 0
	for _, id := range Descendants(all, pid) {
		r, e := Read(root, id, hz, pss)
		if e != nil || r.Start != all[id].Start {
			missing++
			continue
		}
		rows = append(rows, r)
	}
	return rows, missing, nil
}
func SummarizeGroup(cur, prev []Sample) Group {
	g := Group{Members: len(cur), IOComplete: true}
	old := map[int]Sample{}
	for _, s := range prev {
		old[s.PID] = s
	}
	pss := uint64(0)
	complete := len(cur) > 0
	for _, s := range cur {
		g.RSS += s.RSS
		if s.PSS == nil {
			complete = false
		} else {
			pss += *s.PSS
		}
		p, ok := old[s.PID]
		d := Delta(s, p)
		if !ok || d.CPUPercent == nil {
			g.Unmatched++
			g.IOComplete = false
			continue
		}
		g.Matched++
		g.CPUPercent += *d.CPUPercent
		if d.ReadRate == nil || d.WriteRate == nil {
			g.IOComplete = false
		} else {
			g.ReadRate += *d.ReadRate
			g.WriteRate += *d.WriteRate
		}
	}
	current := map[int]string{}
	for _, s := range cur {
		current[s.PID] = s.Start
	}
	for _, s := range prev {
		if current[s.PID] != s.Start {
			g.Departed++
		}
	}
	if complete {
		g.PSS = &pss
	}
	return g
}

// SystemCPU excludes idle/iowait and does not double-count guest time.
func SystemCPU(root string, hz float64) (float64, error) {
	b, e := os.ReadFile(filepath.Join(root, "stat"))
	if e != nil {
		return 0, e
	}
	f := strings.Fields(strings.SplitN(string(b), "\n", 2)[0])
	if len(f) < 8 || f[0] != "cpu" {
		return 0, fmt.Errorf("invalid system CPU counters")
	}
	sum := float64(0)
	for _, i := range []int{1, 2, 3, 6, 7, 8} {
		if i >= len(f) {
			continue
		}
		n, e := strconv.ParseUint(f[i], 10, 64)
		if e != nil {
			return 0, e
		}
		sum += float64(n)
	}
	return sum / hz, nil
}
