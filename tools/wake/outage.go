package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/client"
	"github.com/FireController-FireDevOps/FireController/internal/profile"
)

// When FireController is down it cannot tell anybody, so the helper tells the
// project coordinators itself, from chat addresses it saved while the service
// was up. See docs/worker-wake.md#when-firecontroller-is-down.
const (
	outageCheck   = time.Minute
	outageRefresh = 5 * time.Minute
	// outageBack is how many good answers in a row end an outage.
	outageBack = 2
	// outsideSite tells an outage apart from this machine being offline.
	outsideSite = "https://api.anthropic.com/"
)

// outageChat is where one coordinator lives. Two coordinators can share a chat.
type outageChat struct {
	Kind   string `json:"kind"`
	Host   string `json:"host,omitempty"`
	Target string `json:"target"`
}

// outageState is saved, so a restart neither repeats a notice nor forgets one.
type outageState struct {
	Chats     []outageChat `json:"chats,omitempty"`
	DownSince time.Time    `json:"down_since,omitzero"`
	// Told holds the chats that know about the outage and not yet of its end.
	Told       []outageChat     `json:"told,omitempty"`
	Recoveries []outageRecovery `json:"recoveries,omitempty"`
}

type outageRecovery struct {
	Chat  outageChat `json:"chat"`
	Since time.Time  `json:"since"`
}

type outageWatch struct {
	config   *Config
	instance string
	store    *cursorStore
	now      func() time.Time
	ready    func(context.Context) bool
	online   func(context.Context) bool
	lookup   func(context.Context) ([]outageChat, error)
	send     func(context.Context, *Config, client.WakeLocation, string) error

	state     outageState
	unsaved   bool
	misses    int
	firstMiss time.Time
	answers   int
	refreshed time.Time
	// gaveUp holds chats that refused the current notice for good.
	gaveUp map[outageChat]bool
}

// outageWatches returns one watch for each FireController this machine's logins
// use, or none when the outage notice is off.
func outageWatches(config *Config, store *cursorStore) []*outageWatch {
	if config.OutageMinutes == 0 {
		return nil
	}
	order, bindings, _ := instanceBindings(config) // Watch each readable instance independently.
	var watches []*outageWatch
	for _, id := range order {
		own := bindings[id]
		o := &outageWatch{
			config: config, instance: id, store: store, now: time.Now, send: deliver, gaveUp: map[outageChat]bool{},
			ready:  func(ctx context.Context) bool { return serviceReady(ctx, own[0].Context.ServerURL) },
			online: func(ctx context.Context) bool { return answers(ctx, outsideSite) },
			lookup: func(ctx context.Context) ([]outageChat, error) { return coordinatorChats(ctx, own) },
		}
		if store != nil {
			_ = json.Unmarshal([]byte(store.get(o.key())), &o.state)
		}
		watches = append(watches, o)
	}
	return watches
}

// instanceBindings groups this machine's logins by the FireController they use.
func instanceBindings(config *Config) ([]string, map[string][]profile.Binding, error) {
	var incomplete error
	var refs []profileRef
	refs = append(refs, config.hostWakeSources...)
	for _, w := range config.Workers {
		refs = append(refs, w.candidates...)
	}
	bindings := map[string][]profile.Binding{}
	var order []string
	for _, ref := range refs {
		binding, err := profile.LoadBinding(ref.file, ref.name)
		if err != nil {
			incomplete = errors.New("could not load every coordinator profile")
			continue
		}
		id := binding.Context.InstanceID
		if bindings[id] == nil {
			order = append(order, id)
		}
		bindings[id] = append(bindings[id], binding)
	}
	return order, bindings, incomplete
}

// allCoordinatorChats reads the coordinator chats of every FireController
// this machine's logins use.
func allCoordinatorChats(ctx context.Context, config *Config) ([]outageChat, error) {
	order, bindings, err := instanceBindings(config)
	// Absence from a partial list is not evidence that a chat moved.
	if err != nil {
		return nil, err
	}
	var chats []outageChat
	for _, id := range order {
		found, err := coordinatorChats(ctx, bindings[id])
		if err != nil {
			return nil, err
		}
		for _, chat := range found {
			if !slices.Contains(chats, chat) {
				chats = append(chats, chat)
			}
		}
	}
	return chats, nil
}

func (o *outageWatch) key() string { return "outage/" + o.instance }

func (o *outageWatch) save() {
	data, err := json.Marshal(o.state)
	if err == nil {
		err = o.store.replace(o.key(), string(data))
	}
	o.unsaved = err != nil
	if err != nil {
		log.Printf("outage notice: state not saved: %v", err)
	}
}

func (o *outageWatch) run(ctx context.Context) {
	for ctx.Err() == nil {
		o.check(ctx)
		if !hostWakeWait(ctx, outageCheck) {
			return
		}
	}
}

func (o *outageWatch) check(ctx context.Context) {
	if o.unsaved {
		o.save()
	}
	if o.ready(ctx) {
		o.misses = 0
		o.firstMiss = time.Time{}
		o.answers++
		if o.state.DownSince.IsZero() || o.answers >= outageBack {
			o.up(ctx)
		}
		return
	}
	o.answers = 0
	if !o.online(ctx) {
		return // this machine is offline, or has just woken from sleep
	}
	// Counted, not timed: the clock here can jump and the machine can sleep.
	if o.misses == 0 {
		o.firstMiss = o.now().UTC().Truncate(time.Second)
	}
	o.misses++
	if o.misses < o.config.OutageMinutes {
		return
	}
	if o.state.DownSince.IsZero() {
		o.state.DownSince = o.firstMiss
		clear(o.gaveUp)
		o.save()
		log.Printf("outage notice: FireController has not answered since %s", o.state.DownSince.Format(time.RFC3339))
	}
	if o.held() {
		return
	}
	for _, chat := range o.state.Chats {
		// A chat still waiting for recovery already believes the service is down.
		if slices.Contains(o.state.Told, chat) || o.gaveUp[chat] ||
			slices.ContainsFunc(o.state.Recoveries, func(p outageRecovery) bool { return p.Chat == chat }) {
			continue
		}
		if o.tell(ctx, chat, outageText(o.instance, o.state.DownSince)) {
			o.state.Told = append(o.state.Told, chat)
			o.save()
		}
	}
}

// up refreshes the saved chats and ends an outage, telling only the chats that
// were told about it.
func (o *outageWatch) up(ctx context.Context) {
	ending := !o.state.DownSince.IsZero()
	if ending {
		for _, chat := range o.state.Told {
			o.state.Recoveries = append(o.state.Recoveries, outageRecovery{Chat: chat, Since: o.state.DownSince})
		}
		log.Printf("outage notice: FireController is back, it was down since %s", o.state.DownSince.Format(time.RFC3339))
		o.state.DownSince = time.Time{}
		o.state.Told = nil
		clear(o.gaveUp)
		o.save()
	}
	pending := len(o.state.Recoveries) > 0
	if ending || pending || o.refreshed.IsZero() || o.now().Sub(o.refreshed) >= outageRefresh {
		chats, err := o.lookup(ctx)
		if err != nil {
			log.Printf("outage notice: coordinators not read, keeping the saved ones: %s", describe(err))
			return
		}
		o.refreshed = o.now()
		if !slices.Equal(chats, o.state.Chats) {
			o.state.Chats = chats
			o.save()
		}
	}
	if !pending || o.held() {
		return
	}
	for _, notice := range slices.Clone(o.state.Recoveries) {
		chat := notice.Chat
		// A chat that was paused or has moved since does not need this one.
		if slices.Contains(o.state.Chats, chat) && !o.tell(ctx, chat, outageOverText(o.instance, notice.Since)) && !o.gaveUp[chat] {
			continue
		}
		o.state.Recoveries = slices.DeleteFunc(o.state.Recoveries, func(p outageRecovery) bool { return p.Chat == chat })
		o.save()
	}
}

// held reports whether this machine's quiet hours hold wakes.
func (o *outageWatch) held() bool { return !o.config.quietUntil(o.now()).IsZero() }

// tell sends one notice. A chat that can't be reached for good is not tried
// again; any other failure is tried at the next check.
func (o *outageWatch) tell(ctx context.Context, chat outageChat, text string) bool {
	if err := activity.RLock(ctx); err != nil {
		return false
	}
	defer activity.RUnlock()
	// An earlier notice or the activity wait can cross into quiet hours.
	if o.held() {
		return false
	}
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	err := o.send(ctx, o.config, client.WakeLocation{WakeLocationClaim: client.WakeLocationClaim{Kind: chat.Kind, Host: chat.Host, Target: chat.Target}}, text)
	if err != nil {
		if permanent(err) || errors.Is(err, errNoChat) || errors.Is(err, errElsewhere) {
			o.gaveUp[chat] = true
		}
		log.Printf("outage notice: %s %s not told: %v", chat.Kind, chat.Target, err)
		return false
	}
	log.Printf("outage notice: told %s %s", chat.Kind, chat.Target)
	return true
}

func outageText(instance string, since time.Time) string {
	return fmt.Sprintf("[FireController wake] FireController is down. Instance %s has not answered since %s UTC. "+
		"If your project runs FireController, find the cause and get it back. "+
		"Otherwise carry on with work that doesn't need it and keep what you would have recorded there. "+
		"Don't keep retrying: you get one message when it is back. Message the user only if you need something from them.",
		instance, since.UTC().Format("15:04 on 2 January"))
}

func outageOverText(instance string, since time.Time) string {
	return fmt.Sprintf("[FireController wake] FireController is back. Instance %s was down from %s UTC. "+
		"Record what you kept, then read your inbox and assigned jobs.", instance, since.UTC().Format("15:04 on 2 January"))
}

// directClient never follows a redirect: a login page or a proxy's error page
// is not the service.
var directClient = &http.Client{Timeout: 15 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}

func statusOf(ctx context.Context, address string) int {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, address, nil)
	if err != nil {
		return 0
	}
	response, err := directClient.Do(request)
	if err != nil {
		return 0
	}
	defer response.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(response.Body, 4096))
	return response.StatusCode
}

func answers(ctx context.Context, address string) bool { return statusOf(ctx, address) != 0 }

func serviceReady(ctx context.Context, server string) bool {
	address, err := url.JoinPath(server, "readyz")
	return err == nil && statusOf(ctx, address) == http.StatusOK
}

// coordinatorChats reads where the coordinator of every project these logins
// can see lives, leaving out paused ones. A login the service refuses is
// passed over; any other failure ends the read, so a half-read list never
// replaces the saved one.
func coordinatorChats(ctx context.Context, bindings []profile.Binding) ([]outageChat, error) {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	var chats []outageChat
	var refusal error
	unread := map[string]error{}
	refused := func(err error) bool {
		var ce *client.Error
		return errors.As(err, &ce) && (ce.Status == 401 || ce.Status == 403 || ce.Status == 404)
	}
	seen := map[string]bool{}
	read := func(binding profile.Binding) error {
		c, err := client.New(ctx, binding)
		if err != nil {
			return err
		}
		defer c.Close()
		projects, err := listHostWakeProjects(ctx, c)
		if err != nil {
			return err
		}

		for _, project := range projects {
			if seen[project.ID] {
				continue
			}
			pc, err := c.ForProject(project.ID)
			if err != nil {
				return err
			}
			chat, err := coordinatorChat(ctx, pc)
			if refused(err) {
				unread[project.ID] = err
				continue
			}
			delete(unread, project.ID)
			if err != nil {
				return err
			}
			seen[project.ID] = true
			if chat.Target != "" && !slices.Contains(chats, chat) {
				chats = append(chats, chat)
			}
		}
		return nil
	}
	for _, binding := range bindings {
		if err := read(binding); err != nil {
			if !refused(err) {
				return nil, err
			}
			refusal = err
		}
	}
	for _, err := range unread {
		return nil, err
	}
	if len(seen) == 0 && refusal != nil {
		return nil, refusal
	}
	slices.SortFunc(chats, func(a, b outageChat) int { return strings.Compare(a.Kind+a.Target, b.Kind+b.Target) })
	return chats, nil
}

// coordinatorChat returns an empty chat for a project whose coordinator is
// missing, paused or has not claimed one.
func coordinatorChat(ctx context.Context, c *client.Client) (outageChat, error) {
	roles, err := c.ProjectRoles(ctx)
	if err != nil {
		return outageChat{}, err
	}
	for _, role := range roles.Items {
		if role.Role != "coordinator" || role.State != "held" {
			continue
		}
		pause, err := c.WorkerPause(ctx, role.WorkerID)
		if err != nil || pause.Paused {
			return outageChat{}, err
		}
		location, err := c.WakeLocation(ctx, role.WorkerID)
		return outageChat{Kind: location.Kind, Host: location.Host, Target: location.Target}, err
	}
	return outageChat{}, nil
}
