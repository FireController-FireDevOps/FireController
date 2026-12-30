package main

import (
	"context"
	"errors"
	"log"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/client"
	"github.com/FireController-FireDevOps/FireController/internal/inbox"
	"github.com/FireController-FireDevOps/FireController/internal/profile"
)

const hostWakeIdle = 48 * time.Hour
const hostWakeLimit = 512

type hostWakeService interface {
	HostWakeAttention(context.Context, string, string, int) (client.HostWakeAttentionPage, error)
	WaitForHostWake(context.Context, string, string, int, int) (client.HostWakeAttentionPage, error)
	RevalidateHostWake(context.Context, string, string, int64) (client.HostWakeClaim, error)
	HostWakeBacklog(context.Context, string, string) (client.HostWakeBacklogPage, error)
	WakeInboxDigest(context.Context, ...string) (client.WakeInboxDigest, error)
}

type hostWakePending struct {
	generation int64
	last       time.Time
	cancel     context.CancelFunc
	notifier   *notifier
	signaled   int64
}

// hostWakeRelist is how often a manager login's project list is read again,
// so a project it starts managing is followed without a restart.
const hostWakeRelist = 15 * time.Minute

// hostWakeProjects stops two manager logins on one machine following the same
// project twice.
var hostWakeProjects = struct {
	sync.Mutex
	held map[string]bool
}{held: map[string]bool{}}

func holdHostWakeProject(key string) bool {
	hostWakeProjects.Lock()
	defer hostWakeProjects.Unlock()
	if hostWakeProjects.held[key] {
		return false
	}
	hostWakeProjects.held[key] = true
	return true
}

func releaseHostWakeProject(key string) {
	hostWakeProjects.Lock()
	defer hostWakeProjects.Unlock()
	delete(hostWakeProjects.held, key)
}

func listenHostWake(ctx context.Context, config *Config, source profileRef, updates *selfUpdate) {
	retry := time.Second
	for ctx.Err() == nil {
		err := superviseHostWake(ctx, config, source, updates)
		if ctx.Err() != nil {
			return
		}
		log.Printf("host wake profile %s: %s (retry in %s)", source.name, describe(err), retry)
		if !hostWakeWait(ctx, retry) {
			return
		}
		retry = min(retry*2, time.Minute)
	}
}

// hostWakeProjectClient is the part of the client a supervisor needs.
type hostWakeProjectClient interface {
	ListProjects(context.Context, bool, client.PageOptions) (client.ProjectList, error)
}

// listHostWakeProjects reads every active project the login can see.
func listHostWakeProjects(ctx context.Context, c hostWakeProjectClient) ([]client.ProjectSummary, error) {
	var projects []client.ProjectSummary
	cursor := ""
	for range 100 {
		call, cancel := context.WithTimeout(ctx, 30*time.Second)
		page, err := c.ListProjects(call, false, client.PageOptions{Limit: 100, Cursor: cursor})
		cancel()
		if err != nil {
			return nil, err
		}
		projects = append(projects, page.Items...)
		if !page.HasMore {
			return projects, nil
		}
		if page.Cursor == "" || page.Cursor == cursor {
			return nil, errors.New("project list did not advance")
		}
		cursor = page.Cursor
	}
	return nil, errors.New("project list exceeded 100 pages")
}

type hostWakeEnded struct {
	project string
	err     error
}

// superviseHostWake follows every project the source's manager login can see,
// so one login per machine covers all of its projects. A project it does not
// manage refuses the feed; it is logged once and tried again at the next
// listing.
func superviseHostWake(ctx context.Context, config *Config, source profileRef, updates *selfUpdate) error {
	binding, profileErr := profile.LoadBinding(source.file, source.name)
	if profileErr != nil {
		return profileErr
	}
	connectCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	c, err := client.New(connectCtx, binding)
	cancel()
	if err != nil {
		return err
	}

	defer c.Close()
	running := map[string]context.CancelFunc{}
	refused := map[string]bool{}
	ended := make(chan hostWakeEnded)
	var wg sync.WaitGroup
	defer func() {
		for _, stop := range running {
			stop()
		}
		go func() {
			for range ended {
			}
		}()
		wg.Wait()
		close(ended)
	}()
	ticker := time.NewTicker(hostWakeRelist)
	defer ticker.Stop()
	for {
		projects, err := listHostWakeProjects(ctx, c)
		if err != nil {
			return err
		}
		for _, project := range projects {
			if _, ok := running[project.ID]; ok {
				continue
			}
			held := binding.Context.InstanceID + "/" + project.ID
			if !holdHostWakeProject(held) {
				continue
			}
			pc, err := c.ForProject(project.ID)
			if err != nil {
				releaseHostWakeProject(held)
				return err
			}
			identity := binding.Context
			identity.ProjectID = project.ID
			projectCtx, stop := context.WithCancel(ctx)
			running[project.ID] = stop
			wg.Add(1)
			go func() {
				defer wg.Done()
				defer releaseHostWakeProject(held)
				done := make(chan struct{})
				go func() {
					defer close(done)
					followWorkerLaunches(projectCtx, config.Host, project.Handle, config.ProjectCheckouts[project.Handle], pc)
				}()
				commandsDone := make(chan struct{})
				go func() {
					defer close(commandsDone)
					watchCommands(projectCtx, config, pc)
				}()
				health := make(chan struct{})
				go func() {
					defer close(health)
					followComputer(ctx, projectCtx, config, project.Handle, pc, sampleComputer(config.Host))
				}()
				defer func() {
					stop()
					<-done
					<-commandsDone
					<-health
				}()
				listener, release := updates.watch(pc)
				err := followHostWake(projectCtx, config, identity, listener)
				release()
				ended <- hostWakeEnded{project: project.ID, err: err}
			}()
			if !refused[project.ID] {
				log.Printf("host wake profile %s: following project %s", source.name, project.Handle)
			}
		}
		for waiting := true; waiting; {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case end := <-ended:
				running[end.project]()
				delete(running, end.project)
				if ctx.Err() == nil && !refused[end.project] {
					refused[end.project] = true
					log.Printf("host wake profile %s: project %s stopped: %s (tried again in %s)", source.name, end.project, describe(end.err), hostWakeRelist)
				}
			case <-ticker.C:
				waiting = false
			}
		}
	}
}

func hostWakeWait(ctx context.Context, wait time.Duration) bool {
	timer := time.NewTimer(wait)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return true
	}
}

func hostWakeKey(identity profile.Context, host string) string {
	return "host-wake/" + identity.InstanceID + "/" + identity.ProjectID + "/" + identity.WorkerID + "/" + strings.ToLower(host)
}

func followHostWake(ctx context.Context, config *Config, identity profile.Context, service hostWakeService) error {
	cursorKey := hostWakeKey(identity, config.Host)
	ledger, err := openHostWakeLedger(cursors, cursorKey)
	if err != nil {
		return err
	}
	cursor := ledger.snapshot().Cursor
	prefix := identity.InstanceID + "/" + identity.ProjectID + "/"
	warnedLegacy := false
	pending := map[string]hostWakePending{}
	direct := map[string]bool{}
	for _, worker := range config.Workers {
		direct[worker.key] = true
	}
	defer func() {
		for _, p := range pending {
			p.cancel()
		}
	}()
	findNotifier := func(claim client.HostWakeClaim) (*notifier, error) {
		key := identity.InstanceID + "/" + identity.ProjectID + "/" + claim.WorkerID
		if direct[key] {
			return nil, nil // existing explicit profile has custody of this worker
		}
		p, exists := pending[key]
		if exists && p.generation > claim.ClaimGeneration {
			return nil, nil
		}
		if exists && p.generation != claim.ClaimGeneration {
			p.cancel()
			delete(pending, key)
			exists = false
		}
		if !exists {
			if len(pending) >= hostWakeLimit {
				for key, old := range pending {
					if !old.notifier.outstanding() {
						old.cancel()
						delete(pending, key)
						break
					}
				}
				if len(pending) >= hostWakeLimit {
					return nil, nil
				}
			}
			worker := &Worker{Name: claim.WorkerID, key: key, id: claim.WorkerID}
			worker.manager, _ = service.(wakeReporter)
			n := newNotifier(config, worker, cursors)
			n.hostLookup = func(ctx context.Context) (client.WakeLocation, error) {
				return hostWakeLocation(ctx, service, config.Host, claim)
			}
			n.inboxLookup = func(ctx context.Context) (client.WakeInboxDigest, error) {
				return service.WakeInboxDigest(ctx, claim.WorkerID)
			}
			n.hostReady = func(ctx context.Context, ids []string) (bool, error) {
				reader, ok := service.(jobReadyStatusReader)
				if !ok {
					return false, errors.New("job readiness reader unavailable")
				}
				return recheckJobReady(ctx, reader, claim.WorkerID, ids)
			}
			n.hostRetryJobs = func(batch wakeBatch) error { return ledger.retryJobs(claim, batch) }
			n.hostDone = func(batch wakeBatch) {
				if err := ledger.acknowledge(claim, batch); err != nil {
					log.Printf("host wake checkpoint: acknowledgement not yet saved: %s", describe(err))
				}
			}
			wakeCtx, cancel := context.WithCancel(ctx)
			p = hostWakePending{generation: claim.ClaimGeneration, cancel: cancel, notifier: n}
			go n.run(wakeCtx)
		}
		p.last = time.Now()
		pending[key] = p
		return p.notifier, nil
	}
	// The stream delivers new attention on commit. Once a minute, a separate
	// bounded read also discovers old inboxes that have had no recent events
	// or that already contained messages when their worker claimed this host.
	nextBacklog := time.Now()
	deliverWork := func(work hostWakeWork) {
		n, err := findNotifier(work.Claim)
		if err != nil || n == nil {
			return
		}
		key := prefix + work.Claim.WorkerID
		p := pending[key]
		if work.Sequence <= p.signaled {
			return
		}
		n.observe(work.batch())
		p.signaled = work.Sequence
		pending[key] = p
	}
	resumeWork := func() {
		snapshot := ledger.snapshot()
		ids := make([]string, 0, len(snapshot.Claims))
		for id := range snapshot.Claims {
			ids = append(ids, id)
		}
		slices.Sort(ids)
		for _, id := range ids {
			work := snapshot.Claims[id]
			p, exists := pending[prefix+id]
			if !exists || p.signaled == 0 || p.generation != work.Claim.ClaimGeneration {
				deliverWork(work)
			}
		}
	}
	resumeWork()
	retry := time.Second
	for ctx.Err() == nil {
		var page client.HostWakeAttentionPage
		var err error
		if cursor == "" {
			call, cancel := context.WithTimeout(ctx, 15*time.Second)
			page, err = service.HostWakeAttention(call, config.Host, "", 1)
			cancel()
		} else {
			page, err = service.WaitForHostWake(ctx, config.Host, cursor, 50, int(inboxReminderCheck/time.Second))
		}
		if err != nil {
			var ce *client.Error
			if cursor != "" && errors.As(err, &ce) && (ce.Code == "wake_cursor_unavailable" || ce.Code == "resync_required") {
				cursor = ""
				continue
			}
			if errors.As(err, &ce) && (ce.Status == 401 || ce.Status == 403 || ce.Status == 404) {
				return err
			}
			// Keep coalesced wakes (including quiet-hour deferrals) through transient
			// stream failures. Delivery still independently revalidates the claim.
			log.Printf("host wake stream: %s (retry in %s)", describe(err), retry)
			if !hostWakeWait(ctx, retry) {
				break
			}
			retry = min(retry*2, time.Minute)
			continue
		}
		now := time.Now()
		for k, p := range pending {
			if now.Sub(p.last) > hostWakeIdle && !p.notifier.outstanding() {
				p.cancel()
				delete(pending, k)
			}
		}
		for _, item := range page.Items {
			if !warnedLegacy && item.EventType == "job.ready" && item.JobID == "" {
				log.Printf("host wake feed: missing exact job identity; job-only wake not verified (upgrade the server)")
				warnedLegacy = true
			}
		}
		if reader, ok := service.(pauseReader); ok {
			for _, item := range page.Items {
				if item.EventType != "worker.pause_requested" || direct[prefix+item.WorkerID] {
					continue
				}
				worker := &Worker{Name: item.WorkerID, key: prefix + item.WorkerID, id: item.WorkerID}
				location := client.WakeLocation{Kind: item.Kind, Host: config.Host, Target: item.Target}
				go askToPause(ctx, config, worker, reader, func(context.Context) (client.WakeLocation, error) { return location, nil })
			}
		}
		if len(page.Items) != 0 && page.NextCursor == "" {
			return errors.New("host wake page has attention without a next cursor")
		}
		delta, err := ledger.accept(page.NextCursor, page.Items, direct, prefix)
		if err != nil {
			log.Printf("host wake checkpoint: page not saved; retaining previous cursor: %s", describe(err))
			if !hostWakeWait(ctx, retry) {
				break
			}
			retry = min(retry*2, time.Minute)
			continue
		}
		retry = time.Second
		if page.NextCursor != "" {
			cursor = page.NextCursor
		}
		for _, work := range delta {
			// Existing workers already observed earlier durable work; an unstarted
			// notifier receives its entire backlog rather than only this page.
			p, exists := pending[prefix+work.Claim.WorkerID]
			if exists && p.signaled != 0 && p.generation == work.Claim.ClaimGeneration {
				deliverWork(work)
			}
		}
		resumeWork()
		if !now.Before(nextBacklog) {
			err := scanHostWakeBacklog(ctx, config.Host, service, func(item client.HostWakeBacklogItem) error {
				key := identity.InstanceID + "/" + identity.ProjectID + "/" + item.WorkerID
				oldest, _ := time.Parse(time.RFC3339Nano, item.OldestAt)
				if _, exists := pending[key]; !exists {
					last, _ := time.Parse(time.RFC3339Nano, cursors.get(inboxReminderKey(key)))
					first, every := (client.WakeInboxDigest{ReminderFirstSeconds: item.ReminderFirstSeconds, ReminderEverySeconds: item.ReminderEverySeconds}).ReminderCadence()
					if !inbox.WakeReminderDue(now, oldest, last, first, every) {
						return nil
					}
				}
				n, err := findNotifier(client.HostWakeClaim{WorkerID: item.WorkerID, Kind: item.Kind, Target: item.Target, ClaimGeneration: item.ClaimGeneration})
				if n != nil {
					n.scheduleReminder(oldest, item.ReminderFirstSeconds, item.ReminderEverySeconds)
				}
				return err
			})
			if err != nil && ctx.Err() == nil {
				log.Printf("host wake backlog: %s", describe(err))
			}
			nextBacklog = now.Add(inboxReminderCheck)
		}

	}
	return ctx.Err()
}

func scanHostWakeBacklog(ctx context.Context, host string, service hostWakeService, visit func(client.HostWakeBacklogItem) error) error {
	after := ""
	for {
		call, cancel := context.WithTimeout(ctx, 15*time.Second)
		page, err := service.HostWakeBacklog(call, host, after)
		cancel()
		if err != nil {
			return err
		}
		for _, item := range page.Items {
			if err := visit(item); err != nil {
				return err
			}
		}
		if page.NextAfter == "" {
			return nil
		}
		after = page.NextAfter
	}
}

func hostWakeLocation(ctx context.Context, service hostWakeService, host string, item client.HostWakeClaim) (client.WakeLocation, error) {
	claim, err := service.RevalidateHostWake(ctx, host, item.WorkerID, item.ClaimGeneration)
	if err != nil {
		var ce *client.Error
		if errors.As(err, &ce) && ce.Code == "wake_claim_unavailable" {
			return client.WakeLocation{}, errUnclaimed
		}
		return client.WakeLocation{}, err
	}
	if claim.WorkerID != item.WorkerID || claim.ClaimGeneration != item.ClaimGeneration ||
		claim.Kind != item.Kind || claim.Target != item.Target {
		return client.WakeLocation{}, errUnclaimed
	}
	return client.WakeLocation{
		WorkerID: claim.WorkerID, HostWake: true, Revision: item.ClaimGeneration,
		Kind: claim.Kind, Host: host, Target: claim.Target,
	}, nil
}

// checkHostWake probes the feed of every project the source's login can see
// and reports which ones it may follow.
func checkHostWake(ctx context.Context, host string, source profileRef) (map[string]error, error) {
	binding, profileErr := profile.LoadBinding(source.file, source.name)
	if profileErr != nil {
		return nil, profileErr
	}
	c, err := client.New(ctx, binding)
	if err != nil {
		return nil, err
	}
	defer c.Close()
	projects, err := listHostWakeProjects(ctx, c)
	if err != nil {
		return nil, err
	}
	result := map[string]error{}
	for _, project := range projects {
		pc, err := c.ForProject(project.ID)
		if err == nil {
			// Empty cursor snapshots the head without reading pending attention.
			_, err = pc.HostWakeAttention(ctx, host, "", 1)
		}
		result[project.Handle] = err
	}
	return result, nil
}
