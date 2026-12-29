package computers

import (
	"fmt"
	"math"
	"slices"
	"strings"
	"time"
)

// The levels. Stall is what freezes a computer, so it counts for the whole
// computer and for each memory group on its own: on 24 Dec 2026 the group
// holding every agent chat froze at its limit while gigabytes were still free.
// Stall alone is not trouble. One job held back at its own small limit, or a
// burst of reading back from swap, stalls a computer with plenty of memory
// free, and passes. So it counts at once only where memory is short too, and
// otherwise when it lasts.
const (
	tightStall, worseStall, calmStall = 10, 40, 5 // percent of the last minute
	tightFree, worseFree, calmFree    = 10, 4, 15 // percent of memory
	tightDisk, calmDisk               = 5, 7      // percent of disk
	shortFree, fullGroup              = 25, 90    // where stall counts at once: percent free, percent of its limit

	// lastingFor is how long a stall goes on before it counts anywhere.
	lastingFor = 5 * time.Minute

	// calmFor is how long it must stay calm before it counts as recovered.
	calmFor = 3 * time.Minute
	// stillAfter is when the coordinator hears that a step has not helped.
	stillAfter = 15 * time.Minute
	// QuietAfter is how long without a reading makes a computer quiet.
	QuietAfter = 5 * time.Minute
)

// Chat is a worker's claimed chat on the computer.
type Chat struct {
	WorkerID, Name, Kind, Target string
}

// Notice is an inbox message. An empty WorkerID means the coordinator.
type Notice struct {
	WorkerID, Body string
}

// episode runs from the first tight reading until it has recovered.
type episode struct {
	Started time.Time `json:"started"`
	Stepped time.Time `json:"stepped"`
	Calm    time.Time `json:"calm,omitzero"`
	Still   bool      `json:"still,omitempty"`
	// Acted is false for an episode in which nobody was asked anything.
	Acted  bool   `json:"acted,omitempty"`
	Asked  []Chat `json:"asked,omitempty"`
	Finish *Chat  `json:"finish,omitempty"`
	// FinishStepped records an enabled second step, including when there
	// was no eligible worker to ask. An old nonnil Finish also proves it.
	FinishStepped bool `json:"finish_stepped,omitempty"`
	// Told counts successful request answers, not distinct workers.
	Told int `json:"told,omitempty"`
	// Suppressed holds unanswered pressure asks while steps are off or the helper has stopped reporting. Keep
	// their identities so late answers settle them and resuming needn't duplicate them.
	Suppressed []Ask `json:"suppressed,omitempty"`
	// SupersededHoldIDs are possible late answers to orders already removed
	// from delivery. Unlike Suppressed, they are never sent again.
	SupersededHoldIDs []string `json:"superseded_hold_ids,omitempty"`
}

// Record is the stored state of one computer in one project.
type Record struct {
	ClaudeResets *ExpectedResets `json:"claude_expected,omitempty"`
	CodexResets  *ExpectedResets `json:"codex_expected,omitempty"`
	// Delivery state survives missing readings and helper restarts.
	UsageHeldWorker string       `json:"usage_held_worker,omitempty"`
	UsageWarnedFor  int64        `json:"usage_warned_for,omitempty"`
	Claude          *ClaudeUsage `json:"claude,omitempty"`
	Codex           *CodexUsage  `json:"codex,omitempty"`
	Session         string       `json:"codex_session,omitempty"`
	History         []CodexUsage `json:"codex_history,omitempty"`
	State           string       `json:"state"`
	Since           time.Time    `json:"since"`
	Seen            time.Time    `json:"seen"`
	StepsOn         bool         `json:"steps_on"`
	Reading         Reading      `json:"reading"`
	// Stalling is when the stall that is still going on was first seen.
	Stalling time.Time `json:"stalling,omitzero"`
	Episode  *episode  `json:"episode,omitempty"`
	Pending  []Ask     `json:"pending,omitempty"`
	NextAsk  int64     `json:"next_ask,omitempty"`
	Events   []Event   `json:"events,omitempty"`
}

func share(part, whole int64) float64 {
	if whole == 0 {
		return 100
	}
	return float64(part) * 100 / float64(whole)
}

// stall is the worst of the computer's and its groups' stall.
func (r Reading) stall() float64 {
	worst := 0.0
	if r.StallPercent != nil {
		worst = *r.StallPercent
	}
	for _, group := range r.Groups {
		worst = max(worst, group.StallPercent)
	}
	return worst
}

// shortStall is the worst stall where memory is short too: of the computer when
// little is free, and of a group that is at its limit.
func (r Reading) shortStall() float64 {
	worst := 0.0
	if r.StallPercent != nil && share(r.MemoryFreeMB, r.MemoryTotalMB) < shortFree {
		worst = *r.StallPercent
	}
	for _, group := range r.Groups {
		if share(group.MemoryMB, group.LimitMB) >= fullGroup {
			worst = max(worst, group.StallPercent)
		}
	}
	return worst
}

// Level judges one reading: ok, tight or worse. Any stall counts once it is
// lasting. A low disk is only ever tight, because asking someone to stop a
// program does not free it.
func (r Reading) Level(lasting bool) string {
	stall := r.shortStall()
	if lasting {
		stall = r.stall()
	}
	free, disk := share(r.MemoryFreeMB, r.MemoryTotalMB), share(r.DiskFreeMB, r.DiskTotalMB)
	switch {
	case stall >= worseStall || free < worseFree:
		return Worse
	case stall >= tightStall || free < tightFree || disk < tightDisk:
		return Tight
	}
	return OK
}

func (r Reading) calm() bool {
	return r.stall() < calmStall && share(r.MemoryFreeMB, r.MemoryTotalMB) >= calmFree && share(r.DiskFreeMB, r.DiskTotalMB) >= calmDisk
}

func size(mb int64) string {
	if mb < 1024 {
		return fmt.Sprintf("%d MB", mb)
	}
	return fmt.Sprintf("%.1f GB", float64(mb)/1024)
}

// Saw describes a reading in one or two sentences.
func (r Reading) Saw(chats []Chat) string {
	var parts []string
	if r.StallPercent != nil {
		parts = append(parts, fmt.Sprintf("stalled on memory %.0f%% of the last minute", math.Round(*r.StallPercent)))
	}
	parts = append(parts, fmt.Sprintf("%s of %s memory free", size(r.MemoryFreeMB), size(r.MemoryTotalMB)))
	if share(r.DiskFreeMB, r.DiskTotalMB) < calmDisk {
		parts = append(parts, fmt.Sprintf("%s of %s disk free", size(r.DiskFreeMB), size(r.DiskTotalMB)))
	}
	text := strings.ToUpper(parts[0][:1]) + strings.Join(parts, ", ")[1:] + "."
	for _, group := range r.Groups {
		if group.StallPercent >= calmStall {
			text += fmt.Sprintf(" The group %s is stalled %.0f%%, using %s of its %s limit", group.Name, math.Round(group.StallPercent), size(group.MemoryMB), size(group.LimitMB))
			if group.LimitHits > 0 {
				text += fmt.Sprintf(", which held it back %d times since the last reading", group.LimitHits)
			}
			text += "."
		}
	}
	if len(r.Users) > 0 {
		user := r.Users[0]
		text += fmt.Sprintf(" Biggest user: %s, %s", user.Program, size(user.MemoryMB))
		if chat := chatOf(user, chats); chat != nil {
			text += ", worker " + chat.Name
		} else if user.ChatID != "" {
			text += fmt.Sprintf(", in %s chat %s", map[string]string{"codex": "Codex", "claude": "Claude"}[user.ChatKind], user.ChatID)
		}
		text += "."
	}
	return text
}

func chatOf(user User, chats []Chat) *Chat {
	for _, chat := range chats {
		if user.ChatID != "" && chat.Kind == user.ChatKind && chat.Target == user.ChatID {
			return &chat
		}
	}
	return nil
}

func (r *Record) move(state string, now time.Time) {
	if r.State != state {
		r.State, r.Since = state, now
	}
}

func (r *Record) log(now time.Time, saw, did string) {
	r.Events = append([]Event{{At: now.UTC().Format(time.RFC3339), State: r.State, Saw: saw, Did: did}}, r.Events...)
	r.Events = r.Events[:min(len(r.Events), maxEvents)]
}

func (r *Record) ask(chat Chat, text string) {
	if len(r.Pending) >= maxAnswers {
		return
	}
	r.NextAsk++
	r.Pending = append(r.Pending, Ask{ID: fmt.Sprintf("%d-%d", r.Episode.Started.Unix(), r.NextAsk), ChatKind: chat.Kind, ChatID: chat.Target, Text: "[FireController] " + text})
}

func people(count int) string {
	if count == 1 {
		return "1 worker"
	}
	return fmt.Sprintf("%d workers", count)
}

func requests(count int) string {
	if count == 1 {
		return "1 request"
	}
	return fmt.Sprintf("%d requests", count)
}

func lasted(d time.Duration) string {
	minutes := max(1, int(d.Round(time.Minute)/time.Minute))
	if minutes == 1 {
		return "1 minute"
	}
	if minutes < 120 {
		return fmt.Sprintf("%d minutes", minutes)
	}
	return fmt.Sprintf("%d hours", minutes/60)
}

const reportOnly = "Nothing was done, because FireController only reports for now. "

// Held reports whether new workers wait for this computer to recover.
func (r *Record) Held() bool { return r.StepsOn && r.Episode != nil }

// Apply takes one report and returns the messages it calls for. With steps off
// it says what it would have done and issues no new pressure asks.
func (r *Record) Apply(now time.Time, report Report, steps bool, chats []Chat) []Notice {
	var notices []Notice
	r.applyUsage(now, report)
	r.Claude = report.Claude.Unexpired(now)
	r.ClaudeResets = report.ClaudeResets.Upcoming(now.Unix())
	name := report.Reading.Name
	tell := func(saw, did string) {
		r.log(now, saw, did)
		notices = append(notices, Notice{Body: saw + " " + did})
	}
	gone := r.Seen
	// A report may arrive after a quiet interval but before the monitor
	// records silence (particularly after a controller restart). Neither
	// calm nor stalling can be continuous across that unobserved interval.
	if !gone.IsZero() && now.Sub(gone) >= QuietAfter {
		r.Stalling = time.Time{}
		if r.Episode != nil {
			r.Episode.Calm = time.Time{}
			// The monitor may not have called GoQuiet. Apply the same
			// order suppression before accepting this fresh reading;
			// only renewed pressure may replay original pressure IDs.
			r.suppressPressure()
		}
	}
	r.Seen, r.Reading, r.StepsOn = now, report.Reading, steps
	r.answered(report.Answers)
	// A lost response can leave requests pending across a pause, retirement
	// or moved claim. Send direct requests only to current eligible chats.
	ineligible := func(ask Ask) bool {
		return !slices.ContainsFunc(chats, func(chat Chat) bool {
			return chat.Kind == ask.ChatKind && chat.Target == ask.ChatID
		})
	}
	r.Pending = slices.DeleteFunc(r.Pending, ineligible)
	if r.Episode != nil {
		r.Episode.Suppressed = slices.DeleteFunc(r.Episode.Suppressed, ineligible)
	}
	if report.Stopping {
		r.move(Off, now)
		r.Stalling = time.Time{}
		if r.Episode != nil {
			// Stop sending pressure requests, but retain the recovery recipients.
			// A stopped helper cannot establish continuous calm.
			r.Episode.Calm = time.Time{}
			r.suppressPressure()
		}
		// Without an episode, pending requests are recovery messages from a
		// completed episode. Keep them until answered or a new hold supersedes them.
		return nil
	}
	if r.State == Quiet {
		r.move(OK, now)
		r.Stalling = time.Time{}
		if r.Episode != nil {
			// Those asked before it went quiet still wait to hear that it recovered.
			r.Episode.Calm = time.Time{}
			r.resumePressure(now)
		}
		tell(fmt.Sprintf("%s is back after %s without a reading.", name, lasted(now.Sub(gone))), "New readings are arriving.")
	}
	if r.State == "" || r.State == Off {
		r.move(OK, now)
		if r.Episode != nil {
			r.resumePressure(now)
		}
	}
	if r.Episode != nil && !steps {
		// Asks from before the steps were turned off must not go out,
		// but an unanswered request can be resumed with the same identity.
		r.suppressPressure()
	}
	if r.Episode != nil && steps && !r.Episode.Acted {
		// The steps were just turned on, so take them from the first.
		r.Episode = nil
		r.move(OK, now)
	}
	if report.Reading.stall() < tightStall {
		r.Stalling = time.Time{}
	} else if r.Stalling.IsZero() {
		r.Stalling = now
	}
	lasting := !r.Stalling.IsZero() && now.Sub(r.Stalling) >= lastingFor
	level := report.Reading.Level(lasting)
	if r.Episode == nil {
		if level == OK {
			return notices
		}
		// An enabled new hold supersedes earlier carry-on requests. A
		// report-only episode issues no hold and must retain those requests.
		if steps {
			r.Pending = nil
		}
		r.Episode = &episode{Started: now, Stepped: now, Acted: steps}
		r.move(Tight, now)
		did := r.hold(steps, chats, name)
		saw := name + " is getting tight. "
		if level == Worse {
			r.move(Worse, now)
			did += " " + r.finish(steps, chats, name, true)
			saw = name + " is very short of memory. "
		}
		if lasting {
			saw += fmt.Sprintf("It has kept stalling for %s. ", lasted(now.Sub(r.Stalling)))
		}
		tell(saw+report.Reading.Saw(chats), did)
		return notices
	}
	e := r.Episode
	isFinish := func(ask Ask) bool {
		return e.Finish != nil && ask.ChatKind == e.Finish.Kind && ask.ChatID == e.Finish.Target
	}
	// The episode retains its original finish recipient for recovery, but
	// the unanswered request only applies while Worse and to that exact biggest chat.
	// Hold stale requests without losing their IDs for late answers.
	var biggest *Chat
	if len(r.Reading.Users) > 0 {
		biggest = chatOf(r.Reading.Users[0], chats)
	}
	finishStillBiggest := e.Finish != nil && biggest != nil &&
		biggest.WorkerID == e.Finish.WorkerID && biggest.Kind == e.Finish.Kind && biggest.Target == e.Finish.Target
	if e.Finish != nil && (level != Worse || !finishStillBiggest) {
		r.Pending = slices.DeleteFunc(r.Pending, func(ask Ask) bool {
			if !isFinish(ask) {
				return false
			}
			e.Suppressed = append(e.Suppressed, ask)
			return true
		})
	}
	if steps && level != OK && len(e.Suppressed) > 0 {
		// Only a new pressure reading can resume unanswered pressure asks.
		// The stronger finish request requires Worse and its original chat
		// to be the biggest user again.
		e.Suppressed = slices.DeleteFunc(e.Suppressed, func(ask Ask) bool {
			if isFinish(ask) && (level != Worse || !finishStillBiggest) {
				return false
			}
			r.Pending = append(r.Pending, ask)
			return true
		})
	}
	switch {
	case report.Reading.calm():
		if e.Calm.IsZero() {
			e.Calm = now
		}
		if now.Sub(e.Calm) < calmFor {
			return notices
		}
		r.move(OK, now)
		saw := fmt.Sprintf("%s has recovered, %s after it got tight. ", name, lasted(e.Calm.Sub(e.Started))) + report.Reading.Saw(chats)
		notice := r.carryOn(name, chats)
		did := "Nobody had been asked to do anything, so it recovered without FireController."
		if e.Acted {
			did = fmt.Sprintf("New workers can start there again. The helper reported passing on %s. Those asked are now told to carry on.", requests(e.Told))
		}
		if notice != nil {
			notices = append(notices, *notice)
		}
		r.Episode = nil
		tell(saw, did)
	case level == Worse && (r.State != Worse || steps && !e.finishStepped()):
		e.Calm, e.Stepped, e.Still = time.Time{}, now, false
		saw := name + " is getting worse. "
		if r.State == Worse {
			saw = name + " is still very short of memory. "
		}
		r.move(Worse, now)
		tell(saw+report.Reading.Saw(chats), r.finish(steps, chats, name, false))
	default:
		e.Calm = time.Time{}
		if !e.Still && level != OK && now.Sub(e.Stepped) >= stillAfter {
			e.Still = true
			did := "FireController has no further step. Please look at what is using it."
			if e.Acted {
				did = fmt.Sprintf("The last step has not helped; the helper reported passing on %s. ", requests(e.Told)) + did
			}
			tell(fmt.Sprintf("%s has now been short for %s. ", name, lasted(now.Sub(e.Started)))+report.Reading.Saw(chats), did)
		}
	}
	return notices
}

// suppressPressure holds unanswered orders without sending them while the
// helper is stopped, quiet, or steps are disabled. Only a new pressure reading
// can restore them; answers can still settle these original request IDs.
func (r *Record) suppressPressure() {
	if !r.Episode.Acted {
		return // Pending belongs to an earlier recovery, not this report-only episode.
	}
	r.Episode.Suppressed = append(r.Episode.Suppressed, r.Pending...)
	r.Pending = nil
}

func (e *episode) finishStepped() bool {
	return e.FinishStepped || e.Finish != nil
}

// Resume the same episode, without replacing a previous finish recipient.
func (r *Record) resumePressure(now time.Time) {
	if r.Episode.finishStepped() {
		r.move(Worse, now)
	} else {
		r.move(Tight, now)
	}
}

func (r *Record) answered(answers []Answer) {
	settle := func(asks *[]Ask, answer Answer) bool {
		for i, ask := range *asks {
			if ask.ID != answer.ID {
				continue
			}
			*asks = slices.Delete(*asks, i, i+1)
			if answer.Told && r.Episode != nil && r.Episode.Acted {
				r.Episode.Told++
			}
			return true
		}
		return false
	}
	for _, answer := range answers {
		if !settle(&r.Pending, answer) && r.Episode != nil {
			if settle(&r.Episode.Suppressed, answer) {
				continue
			}
			if i := slices.Index(r.Episode.SupersededHoldIDs, answer.ID); i >= 0 {
				r.Episode.SupersededHoldIDs = slices.Delete(r.Episode.SupersededHoldIDs, i, i+1)
				if answer.Told && r.Episode.Acted {
					r.Episode.Told++
				}
			}
		}
	}
}

// hold is the first step.
func (r *Record) hold(steps bool, chats []Chat, name string) string {
	if !steps {
		return reportOnly + fmt.Sprintf("It would have held back new workers there and asked %s, if working, not to start anything heavy.", people(len(chats)))
	}
	for _, chat := range chats {
		if len(r.Pending) >= maxAnswers {
			break
		}
		r.Episode.Asked = append(r.Episode.Asked, chat)
		r.ask(chat, name+" is short of memory. Please don't start anything heavy there, such as a build, a test run, a local review or another helper chat, until you hear that it has recovered. Carry on with light work.")
	}
	return fmt.Sprintf("New workers for it now wait, and %s, if working, will be asked not to start anything heavy.", people(len(r.Episode.Asked)))
}

// finish is the second step.
func (r *Record) finish(steps bool, chats []Chat, name string, freshEpisode bool) string {
	if steps {
		r.Episode.FinishStepped = true
	}
	var chat *Chat
	if len(r.Reading.Users) > 0 {
		chat = chatOf(r.Reading.Users[0], chats)
	}
	if chat == nil {
		text := "The biggest user is not a worker's own chat, so FireController cannot ask it to stop. Please check it yourself."
		if !steps {
			return reportOnly + text
		}
		return text
	}
	if !steps {
		return reportOnly + "It would have asked worker " + chat.Name + " to finish up or stop what is using the most."
	}
	// A reading can go directly to Worse. Replace this chat's pending
	// first step so the stronger request fits even with all 64 slots busy.
	retainLateAnswer := func(ask Ask) {
		if !freshEpisode && len(r.Episode.SupersededHoldIDs) < maxAnswers {
			r.Episode.SupersededHoldIDs = append(r.Episode.SupersededHoldIDs, ask.ID)
		}
	}
	r.Pending = slices.DeleteFunc(r.Pending, func(ask Ask) bool {
		if ask.ChatKind != chat.Kind || ask.ChatID != chat.Target {
			return false
		}
		retainLateAnswer(ask)
		return true
	})
	// The biggest chat may be beyond the bounded hold roster. Reserve
	// its stronger request by displacing one weaker unanswered hold.
	if len(r.Pending) >= maxAnswers {
		displaced := r.Pending[maxAnswers-1]
		retainLateAnswer(displaced)
		r.Pending = slices.Delete(r.Pending, maxAnswers-1, len(r.Pending))
		if freshEpisode {
			// No order has gone out yet. Do not send recovery to a worker
			// whose hold was displaced before the first reply.
			r.Episode.Asked = slices.DeleteFunc(r.Episode.Asked, func(asked Chat) bool {
				return asked.Kind == displaced.ChatKind && asked.Target == displaced.ChatID
			})
		}
		// After an earlier reply we cannot know whether that hold reached
		// its recipient. Retain their recovery eligibility.
	}
	r.Episode.Finish = chat
	program := r.Reading.Users[0].Program
	r.ask(*chat, fmt.Sprintf("%s is very short of memory, and %s in your chat is using the most (%s). Please finish it soon or stop it safely yourself, and note on your job where you got to. Don't start anything heavy until you get the message to carry on.", name, program, size(r.Reading.Users[0].MemoryMB)))
	return "Worker " + chat.Name + ", if working, will be asked to finish up or stop what is using the most."
}

// carryOn tells those asked earlier. The worker asked to stop may be idle by
// now, so it gets an inbox message, which wakes it.
func (r *Record) carryOn(name string, chats []Chat) *Notice {
	if !r.Episode.Acted {
		return nil // keep unanswered recovery from an earlier enabled episode.
	}
	r.Pending = nil // an ask nobody received yet is no longer true
	finish := r.Episode.Finish
	for _, chat := range r.Episode.Asked {
		if (finish == nil || chat.WorkerID != finish.WorkerID) && slices.ContainsFunc(chats, func(current Chat) bool {
			return current.WorkerID == chat.WorkerID && current.Kind == chat.Kind && current.Target == chat.Target
		}) {
			r.ask(chat, name+" has recovered. You can carry on as normal.")
		}
	}
	if finish == nil {
		return nil
	}
	return &Notice{WorkerID: finish.WorkerID, Body: name + " has recovered, so you can carry on with what FireController asked you to finish or stop."}
}

// GoQuiet records that the readings stopped.
func (r *Record) GoQuiet(now time.Time) Notice {
	before := map[string]string{Tight: "It was already tight.", Worse: "It was already very short of memory."}[r.State]
	if before == "" {
		before = "It looked fine before that."
	}
	r.move(Quiet, now)
	if r.Episode != nil {
		r.Episode.Calm = time.Time{}
		r.suppressPressure()
	}
	// A completed episode's unanswered carry-on requests survive silence.
	saw := fmt.Sprintf("%s has gone quiet: no reading for %s. %s", r.Reading.Name, lasted(now.Sub(r.Seen)), before)
	did := "The user is alerted too. It may be frozen, switched off or offline, and chats there may not answer."
	r.log(now, saw, did)
	return Notice{Body: saw + " " + did}
}

// View is the record as people and agents see it.
func (r Record) View(host string) Computer {
	now := time.Now()
	view := Computer{Claude: r.Claude.Unexpired(now), Codex: r.Codex,
		ClaudeResets: r.ClaudeResets.Upcoming(now.Unix()), CodexResets: r.CodexResets.Upcoming(now.Unix()),
		Host: host, Name: r.Reading.Name, State: r.State, StepsOn: r.StepsOn, Reading: r.Reading, Events: r.Events,
		Since: r.Since.UTC().Format(time.RFC3339), SeenAt: r.Seen.UTC().Format(time.RFC3339),
	}
	if view.Events == nil {
		view.Events = []Event{}
	}
	return view
}
