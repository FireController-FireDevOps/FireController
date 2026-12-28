package computers

import "slices"

// ExpectedResets are advice only. They never replenish a reading or release a hold.
type ExpectedResets struct {
	Weekly int64   `json:"weekly,omitempty"`
	Extra  []int64 `json:"extra,omitempty"`
}

const MaxExtraResets = 31

func (r *ExpectedResets) Valid() bool {
	if r == nil {
		return true
	}
	if r.Weekly < 0 || r.Weekly > 253402300799 || len(r.Extra) > MaxExtraResets {
		return false
	}
	var last int64
	for _, v := range r.Extra {
		if v <= last || v > 253402300799 {
			return false
		}
		last = v
	}
	return true
}

// Filter again at read time in case the helper has stopped reporting.
func (r *ExpectedResets) Upcoming(now int64) *ExpectedResets {
	if r == nil || !r.Valid() {
		return nil
	}
	next := *r
	if next.Weekly <= now {
		next.Weekly = 0
	}
	i, _ := slices.BinarySearch(next.Extra, now+1)
	next.Extra = next.Extra[i:]
	if next.Weekly == 0 && len(next.Extra) == 0 {
		return nil
	}
	return &next
}
