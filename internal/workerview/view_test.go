package workerview

import (
	"math"
	"testing"
)

func TestWorkersWithRemainingWorkCannotRetire(t *testing.T) {
	m := Management{Group: "finished", CanRetire: true, Connection: "unknown", ChatArchive: "none"}
	if !m.ValidFor("management") || !m.ValidFor("finished") || m.ValidFor("waiting") {
		t.Fatal("wrong filter")
	}
	m.Active, m.Blocked, m.Parked = math.MaxInt, math.MaxInt, 2
	if m.ValidFor("finished") {
		t.Fatal("overflow hid work")
	}
	m.Active, m.Blocked, m.Parked = 1, 0, 0
	m.JobIDs = []string{"one"}
	if m.ValidFor("finished") {
		t.Fatal("active job lost")
	}
	m.Group, m.CanRetire, m.RetirementBlockers = "working", false, []string{"jobs"}
	if !m.ValidFor("management") {
		t.Fatal("working group")
	}
}
