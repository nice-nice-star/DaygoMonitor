package monitor

import (
	"testing"
	"time"
)

func TestTreeMembershipAndPIDReuse(t *testing.T) {
	prev := []Sample{{Time: time.Unix(1, 0), Raw: Raw{PID: 1, Start: "a", CPU: 1}}, {Time: time.Unix(1, 0), Raw: Raw{PID: 2, Start: "b", CPU: 2}}}
	cur := []Sample{{Time: time.Unix(2, 0), Raw: Raw{PID: 1, Start: "a", CPU: 2, RSS: 10}}, {Time: time.Unix(2, 0), Raw: Raw{PID: 2, Start: "new", CPU: 200, RSS: 20}}}
	g := SummarizeGroup(cur, prev)
	if g.CPUPercent != 100 || g.Matched != 1 || g.Unmatched != 1 || g.RSS != 30 {
		t.Fatalf("%+v", g)
	}
}
func TestDescendants(t *testing.T) {
	all := map[int]Raw{1: {PID: 1}, 2: {PID: 2, Parent: 1}, 3: {PID: 3, Parent: 2}, 4: {PID: 4, Parent: 9}}
	ids := Descendants(all, 1)
	if len(ids) != 3 {
		t.Fatal(ids)
	}
}

func TestDepartedChildMarksIncompleteInterval(t *testing.T) {
	prev := []Sample{{Time: time.Unix(1, 0), Raw: Raw{PID: 1, Start: "a", CPU: 1}}, {Time: time.Unix(1, 0), Raw: Raw{PID: 2, Start: "b", CPU: 2}}}
	cur := []Sample{{Time: time.Unix(2, 0), Raw: Raw{PID: 1, Start: "a", CPU: 2}}}
	if g := SummarizeGroup(cur, prev); g.Departed != 1 {
		t.Fatalf("%+v", g)
	}
}
