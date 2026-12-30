package main

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"sync"
	"syscall"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/computers"
)

// A schedule belongs to the single default Claude login or one local Codex
// account. Only future dates leave the machine, never the local account key.
type resetSchedule struct {
	Manual   int64
	Extra    []int64
	Observed int64
	Left     float64
	Weekly   int64
	Moved    bool
}

const weekSeconds = 7 * 24 * 60 * 60

func (s *resetSchedule) observe(sampled, reset int64, left float64) {
	if sampled <= s.Observed {
		return
	}
	// A refill before the regular boundary consumes one occurrence, including
	// the case where several projects report the very same reading.
	boundary := s.Weekly
	if boundary <= s.Observed && s.Manual > 0 {
		boundary = s.manualAfter(s.Observed)
	}
	if s.Observed > 0 && left > s.Left && boundary > sampled && len(s.Extra) > 0 {
		s.Extra = s.Extra[1:]
	}
	if reset > sampled {
		if s.Weekly != 0 && (reset-s.Weekly)%weekSeconds != 0 {
			s.Moved = true
		}
		s.Weekly = reset
		s.Manual = 0
	}
	s.Observed, s.Left = sampled, left
	s.prune(sampled)
}

func (s *resetSchedule) prune(now int64) {
	i, _ := slices.BinarySearch(s.Extra, now+1)
	s.Extra = s.Extra[i:]
}

func (s resetSchedule) manualAfter(now int64) int64 {
	if s.Manual > now {
		return s.Manual
	}
	return s.Manual + ((now-s.Manual)/weekSeconds+1)*weekSeconds
}

func (s resetSchedule) expected(now int64, claude bool) *computers.ExpectedResets {
	r := computers.ExpectedResets{Extra: s.Extra}
	if s.Weekly <= now {
		if s.Manual == 0 && claude && !s.Moved && s.Weekly > 0 && now-s.Weekly < weekSeconds {
			r.Weekly = s.Weekly + weekSeconds
		} else if s.Manual > 0 {
			r.Weekly = s.manualAfter(now)
		}
	}
	return r.Upcoming(now)
}

func (s *resetSchedule) update(what, when string, days int, now time.Time) error {
	if what != "extra" && what != "weekly" || days < 1 || days > computers.MaxExtraResets || days != 1 && (what == "weekly" || when == "clear") {
		return errors.New("choose weekly or extra, with 1 to 31 days for extra only")
	}
	if when == "clear" {
		if what == "weekly" {
			s.Manual = 0
		} else {
			s.Extra = nil
		}
		return nil
	}
	at, err := time.Parse(time.RFC3339, when)
	if err != nil || at.Unix() <= now.Unix() {
		return errors.New("give a future RFC3339 time including the UTC offset")
	}
	if what == "weekly" {
		if s.Weekly > now.Unix() {
			return errors.New("the provider already supplies a weekly reset")
		}
		if at.Unix()-now.Unix() > weekSeconds {
			return errors.New("choose a weekly time in the next seven days")
		}
		s.Manual = at.Unix()
		return nil
	}
	s.prune(now.Unix())
	for i := 0; i < days; i++ {
		s.Extra = append(s.Extra, at.In(time.Local).AddDate(0, 0, i).Unix())
	}
	slices.Sort(s.Extra)
	s.Extra = slices.Compact(s.Extra)
	if !(&computers.ExpectedResets{Extra: s.Extra}).Valid() {
		return errors.New("keep at most 31 future extra resets")
	}
	return nil
}

// Serialize this helper's project reporters. A concurrent settings command
// can still decline immediately rather than overwriting a newer edit.
var resetMu sync.Mutex

func withSchedule(home, key string, edit func(*resetSchedule) error) error {
	if home == "" || key == "" || filepath.Base(key) != key {
		return errors.New("no local account")
	}
	resetMu.Lock()
	defer resetMu.Unlock()
	dir := filepath.Join(home, ".local", "state", "fc-wake")
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	lock, err := os.OpenFile(filepath.Join(dir, "reset.lock"), os.O_RDWR|os.O_CREATE|syscall.O_NOFOLLOW, 0600)
	if err != nil {
		return err
	}
	defer lock.Close()
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		return err
	}
	path := filepath.Join(dir, "reset-"+key+".json")
	var prior resetSchedule
	data, err := os.ReadFile(path)
	if err == nil {
		if json.Unmarshal(data, &prior) != nil || !(&computers.ExpectedResets{Weekly: prior.Manual, Extra: prior.Extra}).Valid() {
			return errors.New("cannot read the saved reset times")
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return errors.New("cannot open private reset settings")
	}
	current := prior
	current.Extra = slices.Clone(prior.Extra)
	if err := edit(&current); err != nil {
		return err
	}
	if reflect.DeepEqual(current, prior) {
		return nil
	}
	if err := savePrivateJSON(path, current); err != nil {
		return errors.New("could not save private reset settings")
	}
	return nil
}

func (s *resetSchedule) claude(u *computers.ClaudeUsage) {
	if u != nil {
		for _, w := range u.Windows {
			if w.Minutes == 10080 {
				s.observe(u.Sampled, w.Reset, w.Left)
			}
		}
	}
}

func (s *resetSchedule) codex(u *usageSample) {
	for _, w := range u.Windows {
		if w.Minutes == 10080 {
			s.observe(u.Sampled, w.Reset, float64(w.Left))
		}
	}
}

func (c *computerSampler) expectedResets(report *computers.Report, sample *usageSample, now int64) {
	if report.Stopping || c.disk == "" {
		return
	}
	if defaultClaudeHome(c.disk) {
		_ = withSchedule(c.disk, "claude", func(s *resetSchedule) error {
			s.claude(report.Claude)
			report.ClaudeResets = s.expected(now, true)
			return nil
		})
	}
	if sample != nil && sample.Account != "" {
		_ = withSchedule(c.disk, "codex-"+sample.Account, func(s *resetSchedule) error {
			s.codex(sample)
			report.CodexResets = s.expected(now, false)
			return nil
		})
	}
}

// No profile, login lookup, chat launch or network access on this path.
func editResets(home string, args []string, now time.Time) error {
	if len(args) < 3 || len(args) > 4 || (args[0] != "claude" && args[0] != "codex") {
		return errors.New("usage: fc-wake -usage-reset claude|codex weekly|extra RFC3339|clear [days]")
	}
	days := 1
	if len(args) == 4 {
		var err error
		days, err = strconv.Atoi(args[3])
		if err != nil {
			return errors.New("days must be a number")
		}
	}
	key := args[0]
	var sample *usageSample
	if key == "codex" {
		data, err := os.ReadFile(filepath.Join(home, ".local", "state", "fc-wake", "usage.json"))
		var history []usageSample
		if err != nil || json.Unmarshal(data, &history) != nil || len(history) == 0 {
			return errors.New("no saved Codex reading")
		}
		sample = &history[len(history)-1]
		if sample.Account == "" || !sample.Valid() || sample.Sampled > now.Unix() || now.Unix()-sample.Sampled >= 1200 {
			return errors.New("wait for a fresh Codex reading for this login")
		}
		key += "-" + sample.Account
	} else if !defaultClaudeHome(home) {
		return errors.New("use the default Claude login")
	}
	return withSchedule(home, key, func(s *resetSchedule) error {
		if sample != nil {
			s.codex(sample)
		} else {
			s.claude(lastClaudeUsage(home, now))
		}
		return s.update(args[1], args[2], days, now)
	})
}
