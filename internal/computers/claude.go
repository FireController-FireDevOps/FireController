package computers

import "time"

// ClaudeUsage is a passive observation, never a reason to hold a wake.
// A session can report either limit independently, including fractional use.
type ClaudeUsage struct {
	Sampled int64          `json:"sampled"`
	Windows []ClaudeWindow `json:"windows"`
}

type ClaudeWindow struct {
	Minutes int64   `json:"minutes"`
	Left    float64 `json:"left"`
	Reset   int64   `json:"reset"`
}

func (u ClaudeUsage) Valid() bool {
	if u.Sampled <= 0 || u.Sampled > 253402300799 || len(u.Windows) < 1 || len(u.Windows) > 2 {
		return false
	}
	for i, w := range u.Windows {
		if w.Minutes != 300 && w.Minutes != 10080 || !percent(w.Left) || w.Reset <= u.Sampled || w.Reset > 253402300799 ||
			w.Reset-u.Sampled > w.Minutes*60+3600 || i > 0 && w.Minutes == u.Windows[0].Minutes {
			return false
		}
	}
	return true
}

// ClockSkew is how many seconds ahead of the clock a reading may be.
const ClockSkew = 60

// Unexpired keeps the original observation time, even across helper restarts.
func (u *ClaudeUsage) Unexpired(now time.Time) *ClaudeUsage {
	if u == nil || !u.Valid() || u.Sampled > now.Unix()+ClockSkew {
		return nil
	}
	out := &ClaudeUsage{Sampled: u.Sampled}
	for _, w := range u.Windows {
		if w.Reset > now.Unix() {
			out.Windows = append(out.Windows, w)
		}
	}
	if len(out.Windows) == 0 {
		return nil
	}
	return out
}
