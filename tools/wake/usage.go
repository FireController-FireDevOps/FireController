package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/client"
	"github.com/FireController-FireDevOps/FireController/internal/computers"
)

// When Codex is out of usage, a wake queued in a Codex chat starts a turn that
// fails at once, and the messages it was about look handled. The helper reads
// the account's usage before each Codex wake and holds the wake instead.
// The multi-worker notifier calls usageGate.admit before sending a wake.
const (
	usageFresh       = time.Minute
	usageHeldRecheck = 15 * time.Minute
	usageAfterReset  = 2 * time.Minute
	usageWarnLeft    = computers.WeeklyWarning
	releaseFirst     = 3
	releaseEvery     = 2 * time.Minute
	releaseStale     = 20 * time.Minute
	usageChatRefresh = 5 * time.Minute
	turnWatchEvery   = 30 * time.Second
	turnWatchFor     = 30 * time.Minute
)

const usageStateKey = "codex-usage"

// codexUsage is what the helper needs from one usage reading.
type codexUsage struct {
	account      string
	limits       *rateLimitsReply
	out          bool      // the plan's own usage is used up
	credits      bool      // credits could pay instead
	resetsAt     time.Time // when usage is back, zero when unknown
	weeklyLeft   int       // percent of the weekly allowance left, -1 when unknown
	weeklyResets time.Time
}

type rateWindow struct {
	UsedPercent        int    `json:"usedPercent"`
	WindowDurationMins *int64 `json:"windowDurationMins"`
	ResetsAt           *int64 `json:"resetsAt"`
}

type rateLimitsReply struct {
	// OrdinaryUsageAllowed is the backend's own answer; null means unknown,
	// and then the percentages decide.
	OrdinaryUsageAllowed *bool `json:"ordinaryUsageAllowed"`
	RateLimits           struct {
		Primary   *rateWindow `json:"primary"`
		Secondary *rateWindow `json:"secondary"`
		Credits   *struct {
			Balance    *string `json:"balance"`
			HasCredits bool    `json:"hasCredits"`
			Unlimited  bool    `json:"unlimited"`
		} `json:"credits"`
		RateLimitReachedType *string `json:"rateLimitReachedType"`
	} `json:"rateLimits"`
}

func (r rateLimitsReply) usage() codexUsage {
	limits := r.RateLimits
	u := codexUsage{weeklyLeft: -1}
	var latest time.Time
	weekly := int64(0)
	for _, window := range []*rateWindow{limits.Primary, limits.Secondary} {
		if window == nil {
			continue
		}
		var resets time.Time
		if window.ResetsAt != nil {
			resets = time.Unix(*window.ResetsAt, 0).UTC()
		}
		latest = maxTime(latest, resets)
		if window.UsedPercent >= 100 {
			u.out = true
			u.resetsAt = maxTime(u.resetsAt, resets)
		}
		if window.WindowDurationMins != nil && *window.WindowDurationMins >= 7*24*60 && *window.WindowDurationMins > weekly {
			weekly = *window.WindowDurationMins
			u.weeklyLeft = max(100-window.UsedPercent, 0)
			u.weeklyResets = resets
		}
	}
	if limits.RateLimitReachedType != nil {
		u.out = true
	}
	if r.OrdinaryUsageAllowed != nil {
		u.out = !*r.OrdinaryUsageAllowed
	}
	if u.out && u.resetsAt.IsZero() {
		u.resetsAt = latest
	}
	if c := limits.Credits; c != nil {
		balance := 1.0
		if c.Balance != nil {
			balance, _ = strconv.ParseFloat(*c.Balance, 64)
		}
		u.credits = c.Unlimited || c.HasCredits && balance > 0
	}
	return u
}

// describe is the -check line.
func (u codexUsage) describe(spendCredits bool) string {
	weekly := "weekly allowance unknown"
	if u.weeklyLeft >= 0 {
		weekly = fmt.Sprintf("%d%% of the weekly allowance left, resets at %s", u.weeklyLeft, whenText(u.weeklyResets))
	}
	switch {
	case !u.out:
		return weekly
	case spendCredits && u.credits:
		return "out of usage, credits pay for Codex wakes; " + weekly
	default:
		return "out of usage until " + whenText(u.resetsAt) + ", Codex wakes are held; " + weekly
	}
}

// readCodexUsage asks the shared Codex app-server for the account's usage.
func readCodexUsage(ctx context.Context) (codexUsage, error) {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	rpc, err := dialAppServer(ctx, codexControlSocket())
	if err != nil {
		return codexUsage{}, err
	}
	defer rpc.Close()
	return readAccountUsage(rpc.call)
}

// codexTurn is one recent turn of a Codex chat.
type codexTurn struct {
	ID          string `json:"id"`
	Status      string `json:"status"`
	StartedAt   *int64 `json:"startedAt"`
	CompletedAt *int64 `json:"completedAt"`
	Error       *struct {
		CodexErrorInfo json.RawMessage `json:"codexErrorInfo"`
	} `json:"error"`
}

func (t codexTurn) outOfUsage() bool {
	return t.Error != nil && strings.Trim(string(t.Error.CodexErrorInfo), `"`) == "usageLimitExceeded"
}

func wakeCodexTurn(ctx context.Context, thread string, since int64) (codexTurn, error) {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	rpc, err := dialAppServer(ctx, codexControlSocket())
	if err != nil {
		return codexTurn{}, err
	}
	defer rpc.Close()
	var turns struct {
		Data []codexTurn `json:"data"`
	}
	if err := rpc.call("thread/turns/list", map[string]any{"threadId": thread, "limit": 32, "sortDirection": "desc", "itemsView": "notLoaded"}, &turns); err != nil {
		return codexTurn{}, err
	}
	return selectWakeTurn(turns.Data, since)
}

// A new successful turn after the allowance resets can obscure an earlier
// usage failure between polls. Only inspect completions in this watch window.
func selectWakeTurn(turns []codexTurn, since int64) (codexTurn, error) {
	if len(turns) == 0 {
		return codexTurn{}, errors.New("chat has no turns")
	}
	for _, turn := range turns {
		if turn.CompletedAt != nil && *turn.CompletedAt >= since && turn.outOfUsage() {
			return turn, nil
		}
	}
	return turns[0], nil
}

// usageWaiter is one Codex chat whose wake is held.
type usageWaiter struct {
	Chat  string    `json:"chat"`
	Since time.Time `json:"since"`
	Asked time.Time `json:"asked"`
}

// usageState is saved, so a restart neither repeats a notice nor loses the
// order in which held chats are woken.
type usageState struct {
	Warned      []outageChat  `json:"warned,omitempty"`
	HeldSince   time.Time     `json:"held_since,omitzero"`
	ResetsAt    time.Time     `json:"resets_at,omitzero"`
	Told        []outageChat  `json:"told,omitempty"`         // told Codex is out, not yet that it is back
	PendingBack []outageChat  `json:"pending_back,omitempty"` // still owed a recovery from a previous hold
	WarnedFor   time.Time     `json:"warned_for,omitzero"`
	BackSince   time.Time     `json:"back_since,omitzero"` // the staged release started
	Released    []string      `json:"released,omitempty"`
	Waiting     []usageWaiter `json:"waiting,omitempty"`
}

// usageGate is shared by every notifier on this machine: there is one Codex
// account and one shared app-server.
type usageGate struct {
	reporter usageReporter
	config   *Config
	store    *cursorStore
	now      func() time.Time
	read     func(context.Context) (codexUsage, error)
	lookup   func(context.Context) ([]outageChat, error)
	send     func(context.Context, *Config, client.WakeLocation, string) error
	turn     func(context.Context, string, int64) (codexTurn, error)
	queued   func(context.Context, string) (bool, error)
	every    time.Duration // how often a delivered wake's turn is checked
	// background runs the notice sender; tests run it at once.
	background func(func())

	mu       sync.Mutex
	state    usageState
	reading  codexUsage
	readErr  error
	readAt   time.Time
	forced   bool // a wake's turn ran out of usage; hold until the next reading
	chats    []outageChat
	chatsAt  time.Time
	gaveUp   map[outageChat]bool
	errShown string
	low      string // the low-usage warning to give, if any
	// One notice sender runs at a time, and passes again when asked.
	noticing, noticesAgain bool
}

func newUsageGate(config *Config, store *cursorStore) *usageGate {
	g := &usageGate{
		config: config, store: store, now: time.Now, read: readCodexUsage, send: deliver,
		turn: wakeCodexTurn, queued: codexWakeWaiting, every: turnWatchEvery, gaveUp: map[outageChat]bool{},
		background: func(send func()) { go send() },
		lookup:     func(ctx context.Context) ([]outageChat, error) { return allCoordinatorChats(ctx, config) },
	}
	if store != nil {
		_ = json.Unmarshal([]byte(store.get(usageStateKey)), &g.state)
	}
	return g
}

func (g *usageGate) save() {
	if g.store == nil {
		return
	}
	data, err := json.Marshal(g.state)
	if err == nil {
		err = g.store.replace(usageStateKey, string(data))
	}
	if err != nil {
		log.Printf("codex usage: state not saved: %v", err)
	}
}

// admit says how long a wake for this Codex chat must wait; zero sends it now.
// It never waits for a notice to a coordinator.
func (g *usageGate) admit(ctx context.Context, chat string) time.Duration {
	g.mu.Lock()
	defer g.mu.Unlock()
	now := g.now()
	u, ok := g.current(ctx, now)
	if !ok {
		return 0 // no reading and no known hold before its reset
	}
	defer g.startNotices(ctx)
	if g.holding(u) {
		g.hold(u, now)
		g.wait(chat, now)
		g.save()
		return g.heldWait(now)
	}
	g.warn(u)
	if !g.state.HeldSince.IsZero() {
		g.back(now)
	}
	if g.state.BackSince.IsZero() {
		return 0
	}
	return g.release(chat, now)
}

func (g *usageGate) holding(u codexUsage) bool {
	return g.forced || u.out && !(g.config.CodexSpendCredits && u.credits)
}

// current returns a reading no older than a minute; while held, no older
// than 15 minutes, so an early reset is noticed, and read again soon after
// the expected reset.
func (g *usageGate) current(ctx context.Context, now time.Time) (codexUsage, bool) {
	if g.stale(now) {
		g.reading, g.readErr = g.read(ctx)
		if g.readErr == nil {
			g.reporter.observe(now, g.reading, g.config.CodexSpendCredits)
		} else {
			g.reporter.latest.Store(nil)
		}
		g.readAt = now
		g.forced = false
		if g.readErr != nil && g.readErr.Error() != g.errShown {
			log.Printf("codex usage: read failed: %v", g.readErr)
		}
		g.errShown = ""
		if g.readErr != nil {
			g.errShown = g.readErr.Error()
		}
	}
	// Keep a known hold through a temporary read failure, including on
	// restart. A fresh successful read can still end the hold early.
	if g.readErr != nil && !g.state.HeldSince.IsZero() && (g.state.ResetsAt.IsZero() || now.Before(g.state.ResetsAt)) {
		return codexUsage{out: true, resetsAt: g.state.ResetsAt}, true
	}
	return g.reading, g.readErr == nil || g.forced
}

func (g *usageGate) stale(now time.Time) bool {
	if g.readAt.IsZero() || g.readAt.Before(g.state.ResetsAt) && !now.Before(g.state.ResetsAt) {
		return true
	}
	return now.Sub(g.readAt) >= g.readInterval(now)
}

func (g *usageGate) readInterval(now time.Time) time.Duration {
	if g.state.HeldSince.IsZero() || g.readErr != nil {
		return usageFresh
	}
	if reset := g.state.ResetsAt; !reset.IsZero() && !now.Before(reset) {
		return usageAfterReset
	}
	return usageHeldRecheck
}

func (g *usageGate) heldWait(now time.Time) time.Duration {
	wait := g.readInterval(now) - now.Sub(g.readAt)
	if until := g.state.ResetsAt.Sub(now); until > 0 && until < wait {
		wait = until + 5*time.Second
	}
	return max(wait, time.Second)
}

// A new hold can start before all recipients heard about the recovery.
// Defer those notices until usage is actually available again.
func (g *usageGate) startHold(now time.Time) {
	g.state.HeldSince = now
	g.state.PendingBack, g.state.Told = g.state.Told, nil
	clear(g.gaveUp)
}

// hold starts or continues a hold.
func (g *usageGate) hold(u codexUsage, now time.Time) {
	if g.state.HeldSince.IsZero() {
		g.startHold(now)
		log.Printf("codex usage: out of usage until %s, holding Codex wakes", whenText(u.resetsAt))
	}
	// Even an unknown reset replaces the previous reading's estimate.
	g.state.ResetsAt = u.resetsAt
	// A hold during a staged release stops it; the order is kept.
	g.state.BackSince, g.state.Released = time.Time{}, nil
}

// back ends a hold, owes the coordinators that were told a recovery notice,
// and starts the staged release.
func (g *usageGate) back(now time.Time) {
	log.Printf("codex usage: back, held since %s; waking %d held Codex chats a few at a time", g.state.HeldSince.UTC().Format(time.RFC3339), len(g.state.Waiting))
	for _, chat := range g.state.PendingBack {
		if !slices.Contains(g.state.Told, chat) {
			g.state.Told = append(g.state.Told, chat)
		}
	}
	g.state.PendingBack = nil
	g.state.HeldSince, g.state.ResetsAt = time.Time{}, time.Time{}
	g.state.BackSince, g.state.Released = now, nil
	if len(g.state.Waiting) == 0 {
		g.state.BackSince = time.Time{}
	}
	g.save()
}

// warn notes whether coordinators are owed a low-usage warning, once per
// recipient and reset. The reset can drift by a few seconds.
func (g *usageGate) warn(u codexUsage) {
	g.low = ""
	if u.out || u.weeklyLeft < 0 || u.weeklyLeft > usageWarnLeft || u.weeklyResets.IsZero() {
		return
	}
	if g.state.WarnedFor.Sub(u.weeklyResets).Abs() > time.Minute {
		g.state.WarnedFor = u.weeklyResets
		g.state.Warned = nil
	}
	g.low = usageLowText(u.weeklyLeft, u.weeklyResets)
}

func (g *usageGate) wait(chat string, now time.Time) {
	for i := range g.state.Waiting {
		if g.state.Waiting[i].Chat == chat {
			g.state.Waiting[i].Asked = now
			return
		}
	}
	g.state.Waiting = append(g.state.Waiting, usageWaiter{Chat: chat, Since: now, Asked: now})
	log.Printf("codex usage: wake for Codex chat %s held until usage is back", chat)
}

// release lets three held chats go at once and one more every two minutes,
// the longest held first. A chat whose helper stopped asking is passed over.
func (g *usageGate) release(chat string, now time.Time) time.Duration {
	if slices.Contains(g.state.Released, chat) {
		return 0
	}
	g.wait(chat, now)
	slices.SortStableFunc(g.state.Waiting, func(a, b usageWaiter) int {
		if c := a.Since.Compare(b.Since); c != 0 {
			return c
		}
		return strings.Compare(a.Chat, b.Chat)
	})
	ahead := 0
	for _, w := range g.state.Waiting {
		if w.Chat == chat {
			break
		}
		if now.Sub(w.Asked) < releaseStale {
			ahead++
		}
	}
	slots := releaseFirst + int(now.Sub(g.state.BackSince)/releaseEvery) - len(g.state.Released)
	if ahead >= slots {
		g.save()
		next := g.state.BackSince.Add(releaseEvery * time.Duration(len(g.state.Released)+ahead-releaseFirst+1))
		return min(max(next.Sub(now), time.Second), time.Minute)
	}
	g.state.Waiting = slices.DeleteFunc(g.state.Waiting, func(w usageWaiter) bool { return w.Chat == chat })
	g.state.Released = append(g.state.Released, chat)
	log.Printf("codex usage: woke held Codex chat %s", chat)
	if !slices.ContainsFunc(g.state.Waiting, func(w usageWaiter) bool { return now.Sub(w.Asked) < releaseStale }) {
		g.state.BackSince, g.state.Released, g.state.Waiting = time.Time{}, nil, nil
	}
	g.save()
	return 0
}

// limitHit records a wake whose turn failed because Codex is out of usage:
// Codex wakes are held until the next reading.
func (g *usageGate) limitHit(chat string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	now := g.now()
	g.forced, g.readAt = true, now
	g.reading.out = true
	g.reporter.latest.Store(nil)
	if g.state.HeldSince.IsZero() {
		g.startHold(now)
		log.Printf("codex usage: a wake's turn in Codex chat %s ran out of usage, holding Codex wakes", chat)
	}
	g.state.BackSince, g.state.Released = time.Time{}, nil
	g.wait(chat, now)
	g.save()
}

type usageNoticeKind int

const (
	usageOut usageNoticeKind = iota
	usageLow
	usageBack
)

type usageNotice struct {
	kind usageNoticeKind
	chat outageChat
}

// startNotices sends owed notices outside the admission lock, which its caller
// holds. One sender runs at a time; an admission during it asks for another pass.
func (g *usageGate) startNotices(ctx context.Context) {
	stale := g.chatsStale() && (!g.state.HeldSince.IsZero() || g.low != "")
	owesBack := g.state.HeldSince.IsZero() && len(g.state.Told) > 0
	if _, owed := g.nextNotice(g.chats, false, nil); !owed && !stale && !owesBack {
		return
	}
	g.noticesAgain = true
	if g.noticing {
		return
	}
	g.noticing = true
	// A notice outlives the wake that found it owed.
	ctx = context.WithoutCancel(ctx)
	g.background(func() {
		for g.anotherPass() {
			g.sendNotices(ctx)
		}
	})
}

func (g *usageGate) anotherPass() bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.noticing, g.noticesAgain = g.noticesAgain, false
	return g.noticing
}

func (g *usageGate) chatsStale() bool {
	return g.chatsAt.IsZero() || g.now().Sub(g.chatsAt) >= usageChatRefresh
}

func (g *usageGate) sendNotices(ctx context.Context) {
	if err := activity.RLock(ctx); err != nil {
		return
	}
	defer activity.RUnlock()
	chats, fresh := g.noticeChats(ctx)
	tried := map[usageNotice]bool{}
	for {
		g.mu.Lock()
		notice, ok := g.nextNotice(chats, fresh, tried)
		text, held, warned := g.noticeText(notice.kind), g.state.HeldSince, g.state.WarnedFor
		g.mu.Unlock()
		if !ok {
			return
		}
		tried[notice] = true
		told, refused := g.tell(ctx, notice.chat, text)
		g.mu.Lock()
		g.noticeSent(notice, told, refused, held, warned)
		g.mu.Unlock()
	}
}

// noticeChats reads the coordinators. The cached list can predate a pause or a
// move, so a recovery needs a fresh one; a failed lookup leaves its original
// recipients pending.
func (g *usageGate) noticeChats(ctx context.Context) (chats []outageChat, fresh bool) {
	g.mu.Lock()
	chats = g.chats
	refresh := g.chatsStale() || g.state.HeldSince.IsZero() && len(g.state.Told) > 0
	g.mu.Unlock()
	if !refresh {
		return chats, false
	}
	current, err := g.lookup(ctx)
	if err != nil {
		log.Printf("codex usage: coordinators not read: %s", describe(err))
		return chats, false
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	g.chats, g.chatsAt = current, g.now()
	return current, true
}

// nextNotice picks one owed notice from the current state, so a hold that
// starts or ends between two notices changes what the next one says.
func (g *usageGate) nextNotice(chats []outageChat, fresh bool, tried map[usageNotice]bool) (usageNotice, bool) {
	if !g.state.HeldSince.IsZero() {
		for _, chat := range chats {
			notice := usageNotice{usageOut, chat}
			// A coordinator that lives in Codex can't read the notice now.
			if chat.Kind != "codex" && !slices.Contains(g.state.Told, chat) && !g.gaveUp[chat] && !tried[notice] {
				return notice, true
			}
		}
		return usageNotice{}, false
	}
	if g.low != "" {
		for _, chat := range chats {
			notice := usageNotice{usageLow, chat}
			if !slices.Contains(g.state.Warned, chat) && !tried[notice] {
				return notice, true
			}
		}
	}
	if fresh {
		told := len(g.state.Told)
		g.state.Told = slices.DeleteFunc(g.state.Told, func(chat outageChat) bool { return !slices.Contains(chats, chat) })
		if len(g.state.Told) != told {
			g.save()
		}
		for _, chat := range g.state.Told {
			if notice := (usageNotice{usageBack, chat}); !tried[notice] {
				return notice, true
			}
		}
	}
	return usageNotice{}, false
}

func (g *usageGate) noticeText(kind usageNoticeKind) string {
	switch kind {
	case usageOut:
		return usageOutText(g.state.ResetsAt)
	case usageLow:
		return g.low
	default:
		return usageBackText()
	}
}

// noticeSent records one attempt. The hold or the weekly reset it was about
// can have changed while the notice was on its way.
func (g *usageGate) noticeSent(notice usageNotice, told, refused bool, held, warned time.Time) {
	chat := notice.chat
	switch notice.kind {
	case usageOut:
		if refused && g.state.HeldSince.Equal(held) {
			g.gaveUp[chat] = true
		}
		if !told {
			return
		}
		if !slices.Contains(g.state.Told, chat) {
			g.state.Told = append(g.state.Told, chat)
		}
		// Usage came back meanwhile: this chat is owed that news too.
		g.noticesAgain = g.noticesAgain || g.state.HeldSince.IsZero()
	case usageLow:
		if !told || !g.state.WarnedFor.Equal(warned) {
			return
		}
		g.state.Warned = append(g.state.Warned, chat)
	case usageBack:
		if !told && !refused {
			return
		}
		same := func(c outageChat) bool { return c == chat }
		g.state.Told = slices.DeleteFunc(g.state.Told, same)
		g.state.PendingBack = slices.DeleteFunc(g.state.PendingBack, same)
	}
	g.save()
}

// tell sends one notice and says whether it arrived, or was refused for good.
func (g *usageGate) tell(ctx context.Context, chat outageChat, text string) (told, refused bool) {
	// The Controller message itself wakes a login-backed routine. Calling
	// /run here would wake it a second time without the reason.
	if chat.Kind == "routine" && len(g.config.hostWakeSources) > 0 && g.config.storedPrompt(chat.Target) {
		return true, false
	}
	if g.config.QuietHours != nil && !g.config.quietUntil(g.now()).IsZero() {
		return false, false
	}
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	err := g.send(ctx, g.config, client.WakeLocation{WakeLocationClaim: client.WakeLocationClaim{Kind: chat.Kind, Host: chat.Host, Target: chat.Target}}, text)
	if err != nil {
		log.Printf("codex usage: %s %s not told: %v", chat.Kind, chat.Target, err)
		return false, permanent(err) || errors.Is(err, errNoChat) || errors.Is(err, errElsewhere)
	}
	log.Printf("codex usage: told %s %s", chat.Kind, chat.Target)
	return true, false
}

func whenText(at time.Time) string {
	if at.IsZero() {
		return "an unknown time"
	}
	return at.UTC().Format("15:04 UTC on Monday 2 January")
}

func usageOutText(resets time.Time) string {
	back := "It is not known when it is back."
	if !resets.IsZero() {
		back = "It is back at " + whenText(resets) + "."
	}
	return "[FireController wake] Codex is out of usage. " + back + " " +
		"Codex chats are not woken until then; their messages wait in the inbox and nothing is lost. " +
		"When it is back you get one message, and the waiting chats are woken a few at a time. " +
		"Carry on with work that doesn't need Codex. Message the user only if you need something from them."
}

func usageBackText() string {
	return "[FireController wake] Codex has usage again. The Codex chats that waited are being woken now, a few at a time, the longest waiting first."
}

func usageLowText(left int, resets time.Time) string {
	return fmt.Sprintf("[FireController wake] Codex has %d%% of this week's usage left. It resets at %s. "+
		"Keep Codex for the work that needs it. If it runs out, Codex chats wait until it is back and you are told.", left, whenText(resets))
}

func usageRetryKey(worker string) string { return "usage-retry/" + worker }

func jobCount(count int) string {
	if count == 0 {
		return ""
	}
	return strconv.Itoa(count)
}

// A queued turn has already advanced the stream checkpoint. Inbox reminders
// can recover messages, but job-only wakes need their hints saved again.
func (n *notifier) retryTurn(batch wakeBatch) {
	retries := 0
	if batch.jobs > 0 {
		var err error
		if n.hostRetryJobs != nil {
			err = n.hostRetryJobs(batch)
		} else if n.state != nil {
			retries = batch.jobs
			n.savedRetries += retries
			err = n.state.replace(usageRetryKey(n.worker.key), jobCount(n.savedRetries))
		}
		if err != nil {
			log.Printf("worker %s: job wake retry not saved: %v", n.worker.name(), err)
		}
	}
	// The first delivery already advanced the cursor and acknowledged
	// these messages. Only the restored job IDs need acknowledging again.
	n.observe(wakeBatch{retryInbox: true, jobs: batch.jobs, retryJobs: retries, hostJobs: batch.hostJobs, hostSequence: batch.hostSequence})
}

// watchTurn checks how the turn that takes a Codex wake ends. A turn that
// fails because Codex is out of usage did not deliver the wake: its counts go
// back into the pending wake and Codex wakes are held. A newer wake for
// this worker takes over its job hints and starts a fresh watch if the chat changes.
func (n *notifier) watchTurn(parent context.Context, thread string, batch wakeBatch) error {
	g := n.usage
	if g == nil {
		return nil
	}
	n.turnMu.Lock()
	if batch.jobs > 0 && n.hostDone == nil && n.state != nil {
		// An older turn may have failed while this send was in flight.
		// Transfer only retries actually carried by this batch.
		remaining := n.savedRetries - batch.retryJobs
		count := remaining + n.watched.jobs + batch.jobs
		if err := n.state.replace(usageRetryKey(n.worker.key), strconv.Itoa(count)); err != nil {
			n.turnMu.Unlock()
			return err
		}
		n.savedRetries = remaining
		batch.retryJobs = 0
	}
	if n.stopTurn != nil {
		n.stopTurn()
	}
	lifetime, stop := context.WithCancel(parent)
	n.stopTurn = stop
	n.turnWatch++
	watch := n.turnWatch
	if n.watchThread != thread || n.watched.empty() {
		n.watchSince = n.lastWake.Unix()
	}
	n.watchThread = thread
	n.watched.add(batch)
	since := n.watchSince
	n.turnMu.Unlock()
	// Codex can fail immediately while the helper is still saving the
	// cursor or reporting delivery. Use the start of this send attempt.
	sent := n.lastWake.Unix()
	queuedAt := n.queuedAt
	go func() {
		defer stop()
		var running bool
		for range int(turnWatchFor / max(g.every, time.Millisecond)) {
			if !hostWakeWait(lifetime, g.every) {
				return
			}
			n.turnMu.Lock()
			current := n.turnWatch == watch
			n.turnMu.Unlock()
			if !current {
				return
			}
			ctx, cancel := context.WithTimeout(lifetime, 20*time.Second)
			// Read the queue first. A turn observed before a pending wake
			// leaves the queue cannot confirm that wake.
			running = false
			waiting, err := g.queued(ctx, thread)
			if err != nil || waiting {
				cancel()
				continue
			}
			turn, err := g.turn(ctx, thread, since)
			cancel()
			if err == nil && turn.Status == "inProgress" {
				// A steer can join the running turn. A queued wake needs
				// proof this turn started after it was queued.
				running = queuedAt.IsZero() || turn.StartedAt != nil && *turn.StartedAt > queuedAt.Unix()
				continue
			}
			if err != nil || turn.CompletedAt == nil || *turn.CompletedAt < sent && !(turn.outOfUsage() && *turn.CompletedAt >= since) {
				continue
			}
			// The queue can empty before the new turn is visible. An older
			// completion cannot settle the jobs. Whole seconds cannot distinguish
			// two starts in the same second. Still recover a known usage
			// failure anywhere in the window, including an overlapping wake.
			if !queuedAt.IsZero() && !turn.outOfUsage() && (turn.StartedAt == nil || *turn.StartedAt <= queuedAt.Unix()) {
				continue
			}
			n.turnMu.Lock()
			defer n.turnMu.Unlock()
			if n.turnWatch != watch || lifetime.Err() != nil {
				return
			}
			if turn.outOfUsage() {
				g.limitHit(thread)
				n.retryTurn(n.watched)
				// The retry owns the saved hints now.
				n.watched = wakeBatch{}
			} else {
				n.settleTurnJobs()
			}
			return
		}
		n.turnMu.Lock()
		defer n.turnMu.Unlock()
		if n.turnWatch == watch && lifetime.Err() == nil {
			if running {
				n.settleTurnJobs()
				return
			}
			// Expiry proves neither delivery nor a usage failure. Restore only
			// job-bearing batches for the normal readiness checks, without a hold.
			if n.watched.jobs > 0 {
				n.retryTurn(n.watched)
			}
			n.watched = wakeBatch{}
		}
	}()
	return nil
}

// Called under turnMu on a confirmed turn, only by the current
// watcher. Never acknowledge messages or a newer sequence for the same job.
func (n *notifier) settleTurnJobs() {
	b := n.watched
	n.watched = wakeBatch{}
	if b.jobs == 0 {
		return
	}
	if n.hostDone != nil {
		n.hostDone(wakeBatch{hostSequence: b.hostSequence, hostJobs: b.hostJobs})
	} else if n.state != nil {
		if err := n.state.replace(usageRetryKey(n.worker.key), jobCount(n.savedRetries)); err != nil {
			log.Printf("worker %s: completed job wake may repeat after restart: %v", n.worker.name(), err)
		}
	}
}
