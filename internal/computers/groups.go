package computers

import (
	"cmp"
	"slices"
)

// BoundedGroups retains the ranking and both pressure witnesses used by Level:
// the worst overall stall, and the worst stall at a group's own memory limit.
// A truncated report must not change the immediate or lasting pressure level.
func BoundedGroups(groups []Group) []Group {
	out := append([]Group{}, groups...)
	slices.SortStableFunc(out, func(a, b Group) int {
		return cmp.Or(cmp.Compare(b.StallPercent, a.StallPercent),
			cmp.Compare(share(b.MemoryMB, b.LimitMB), share(a.MemoryMB, a.LimitMB)))
	})
	if len(out) <= maxGroups {
		return out
	}
	if full := slices.IndexFunc(out, func(group Group) bool {
		return share(group.MemoryMB, group.LimitMB) >= fullGroup
	}); full >= maxGroups {
		out[maxGroups-1] = out[full]
	}
	return out[:maxGroups]
}
