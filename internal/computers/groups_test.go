package computers

import (
	"slices"
	"testing"
)

func TestBoundedGroupsRetainsBothPressureWitnesses(t *testing.T) {
	base := []Group{
		{Name: "a", MemoryMB: 50, LimitMB: 100, StallPercent: 90},
		{Name: "b", MemoryMB: 60, LimitMB: 100, StallPercent: 80},
		{Name: "c", MemoryMB: 89, LimitMB: 100, StallPercent: 70},
	}
	for _, tc := range []struct {
		name  string
		extra []Group
		want  []string
		level string
	}{
		{"full below top three", []Group{{Name: "full", MemoryMB: 90, LimitMB: 100, StallPercent: 40}}, []string{"a", "b", "full"}, Worse},
		{"highest full already selected", []Group{{Name: "full", MemoryMB: 90, LimitMB: 100, StallPercent: 85}}, []string{"a", "full", "b"}, Worse},
		{"no full", nil, []string{"a", "b", "c"}, OK},
		{"multiple full", []Group{{Name: "low", MemoryMB: 100, LimitMB: 100, StallPercent: 5}, {Name: "full", MemoryMB: 90, LimitMB: 100, StallPercent: 30}}, []string{"a", "b", "full"}, Tight},
	} {
		t.Run(tc.name, func(t *testing.T) {
			groups := append(slices.Clone(base), tc.extra...)
			before := slices.Clone(groups)
			sample := Reading{MemoryTotalMB: 1000, MemoryFreeMB: 500, DiskTotalMB: 1000, DiskFreeMB: 500, Groups: groups}
			bounded := sample
			bounded.Groups = BoundedGroups(groups)
			names := []string{}
			for _, group := range bounded.Groups {
				names = append(names, group.Name)
			}
			if !slices.Equal(names, tc.want) || !slices.Equal(groups, before) ||
				bounded.Level(false) != tc.level || bounded.Level(false) != sample.Level(false) ||
				bounded.Level(true) != sample.Level(true) ||
				bounded.stall() != sample.stall() || bounded.shortStall() != sample.shortStall() ||
				bounded.calm() != sample.calm() {
				t.Fatalf("selection=%v wanted=%v original=%+v bounded=%+v", names, tc.want, sample, bounded)
			}
		})
	}
}

func TestBoundedGroupsStableRatioTieWithoutOverflow(t *testing.T) {
	groups := []Group{
		{Name: "less", MemoryMB: 1 << 39, LimitMB: 1 << 40, StallPercent: 10},
		{Name: "first", MemoryMB: 1 << 40, LimitMB: 1 << 40, StallPercent: 10},
		{Name: "second", MemoryMB: 1 << 39, LimitMB: 1 << 39, StallPercent: 10},
	}
	out := BoundedGroups(groups)
	if out[0].Name != "first" || out[1].Name != "second" || out[2].Name != "less" {
		t.Fatal(out)
	}
}
