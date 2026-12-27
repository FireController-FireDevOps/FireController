// Package publicview lets a signed-out visitor look round the real pages of a
// published project. It asks the signed-in routes in process and sends on only
// the fields that the table in fields.go marks as public. See docs/public-site.md.
package publicview

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/apiroutes"
	"github.com/FireController-FireDevOps/FireController/internal/core"
	"github.com/FireController-FireDevOps/FireController/internal/publicsite"
)

const base = "/api/v1/public/projects/{slug}/view"

const (
	copyAge     = 30 * time.Second
	copyLimit   = 512
	copyBytes   = 32 << 20
	answerBytes = 4 << 20
	readWait    = 8 * time.Second
)

// Index says which pages a visitor can open.
type Index struct {
	Slug           string `json:"slug"`
	Repository     string `json:"repository"`
	Project        bool   `json:"project"`
	Reviews        bool   `json:"reviews"`
	HostedFindings bool   `json:"hosted_findings"`
	CLIFindings    bool   `json:"cli_findings"`
	Changes        bool   `json:"changes"`
	Jobs           bool   `json:"jobs"`
	Workers        bool   `json:"workers"`
}

func (i Index) any() bool { return i.Project || i.Reviews || i.Changes || i.Jobs || i.Workers }

// access is what the switches and the repository allow right now.
type access struct {
	publicsite.VisitorAccess
	Index
	// RepositoryPublic is whether anyone can read the repository, when a page asks.
	RepositoryPublic bool
	shown            shownJobs
	// Resolves once while filtering a response, including every internal page.
	workers func() (map[string]bool, error)
}

// shownJobs are the jobs that visitors may see. Any other job is hidden, also one
// created after this was read.
type shownJobs struct {
	ids      map[string]bool
	sum      string
	versions string
}

func (a access) hidden(job string) bool { return !a.shown.ids[job] }

func (s *Service) shownJobs(ctx context.Context, project string) (shownJobs, error) {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	rows, err := s.store.DB().QueryContext(ctx, `SELECT v.job_id,j.revision FROM job_visitors v JOIN jobs j ON j.project_id=v.project_id AND j.id=v.job_id WHERE v.project_id=? ORDER BY v.job_id`, project)
	if err != nil {
		return shownJobs{}, unavailable()
	}
	defer rows.Close()
	out, sum, versions := shownJobs{ids: map[string]bool{}}, sha256.New(), sha256.New()
	for rows.Next() {
		var id string
		var revision int64
		if err := rows.Scan(&id, &revision); err != nil {
			return shownJobs{}, unavailable()
		}
		out.ids[id] = true
		sum.Write([]byte(id + "\n"))
		versions.Write([]byte(strconv.FormatInt(revision, 10) + "\n"))
	}
	if rows.Err() != nil {
		return shownJobs{}, unavailable()
	}
	out.sum = hex.EncodeToString(sum.Sum(nil))
	out.versions = hex.EncodeToString(versions.Sum(nil))
	return out, nil
}

// read is one signed-in route that visitors may use, always with GET.
type read struct {
	path    string // below the project, as registered
	shape   string // "" for a plain list of items
	item    string
	queries []string
	headers map[string]string
	allowed func(access, *http.Request) bool
	trim    func(context.Context, *Service, access, *http.Request, object) error
}

var reads = []read{
	{path: "map/overview", shape: "ProjectMapOverview", allowed: func(a access, _ *http.Request) bool { return a.Index.Project }, trim: trimOverview},
	{path: "reviews/queue", shape: "ReviewQueue", queries: []string{"limit", "cursor", "view", "include_observation", "include_merge_status", "include_ci_counts"},
		headers: map[string]string{"X-FC-Review-Start": "v2", "X-FC-Queue-Topology": "v1", "X-FC-CI-Timing": "v1"}, allowed: reviewsOn},
	{path: "reviews/pulls/{number}", shape: "ReviewPull", queries: []string{"snapshot", "include_merge_status"},
		headers: map[string]string{"X-FC-Review-Start": "v2"}, allowed: reviewsOn},
	{path: "reviews/pulls/{number}/runs", shape: "ReviewRuns", queries: []string{"limit", "cursor", "view", "channel", "snapshot"},
		headers: map[string]string{"X-FC-Review-Start": "v2"}, allowed: reviewsOn},
	{path: "reviews/runs/{run_id}", shape: "ReviewRunDetail", queries: []string{"cursor", "view", "page", "snapshot"},
		headers: map[string]string{"X-FC-Review-Start": "v2"}, allowed: func(a access, _ *http.Request) bool { return a.Index.HostedFindings || a.Index.CLIFindings }, trim: trimFindings},
	{path: "reviews/rounds/progress", shape: "ReviewProgress", queries: []string{"pull_numbers", "view", "include_activity_evidence", "include_source_retry", "include_reply_wait", "include_queued_since", "include_deployment_draining", "include_hosted_cooldown", "include_chat_limit", "include_unreadable", "include_confirmed_start", "include_queue_place"},
		headers: map[string]string{"X-FC-Review-Start": "v2", "X-FC-Review-Fix-Status": "v2", "X-FC-Operation-Wait": "5", "X-FC-Review-Queue-Details": "v3"}, allowed: reviewsOn},
	{path: "changes", shape: "JobChanges", headers: map[string]string{"X-FC-Job-Closing": "1"},
		allowed: func(a access, _ *http.Request) bool { return a.Index.Changes }, trim: trimChanges},
	{path: "jobs", item: "JobSummary", queries: []string{"limit", "cursor", "status", "worker_id"},
		headers: map[string]string{"X-FC-Job-Finish": "1", "X-FC-Job-Closing": "1"}, allowed: jobsOn, trim: trimJobs},
	{path: "workers", item: "Worker", queries: []string{"limit", "cursor"},
		allowed: func(a access, _ *http.Request) bool { return a.Index.Workers || a.Index.Jobs }, trim: trimWorkers},
	{path: "workers/{worker_id}", shape: "Worker", allowed: func(a access, _ *http.Request) bool { return a.Index.Workers }, trim: trimWorker},
	{path: "roles", item: "ProjectRole", allowed: func(a access, _ *http.Request) bool { return a.Index.Workers }, trim: trimRoles},
}

var selector = regexp.MustCompile(`^[A-Za-z0-9_-]{1,128}$`)

// target fills in the signed-in path from the visitor's own selectors.
func (r read) target(request *http.Request) (string, error) {
	parts := strings.Split(r.path, "/")
	for i, part := range parts {
		if name, ok := strings.CutPrefix(part, "{"); ok {
			parts[i] = request.PathValue(strings.TrimSuffix(name, "}"))
			if !selector.MatchString(parts[i]) {
				return "", notFound()
			}
		}
	}
	return strings.Join(parts, "/"), nil
}

func reviewsOn(a access, _ *http.Request) bool { return a.Index.Reviews }

// jobsOn allows active and blocked jobs, and with the Workers switch also what
// one worker finished. Parked and dropped jobs stay private.
func jobsOn(a access, r *http.Request) bool {
	query := r.URL.Query()
	switch query.Get("status") {
	case "active", "blocked":
		return a.Index.Jobs || a.Index.Workers
	case "completed":
		return a.Index.Workers && query.Get("worker_id") != ""
	}
	return false
}

func trimJobs(_ context.Context, _ *Service, a access, r *http.Request, in object) error {
	status := r.URL.Query().Get("status")
	if status == "completed" {
		visible, err := a.workers()
		if err != nil {
			return err
		}
		if !visible[r.URL.Query().Get("worker_id")] {
			return notFound()
		}
	}
	keep(in, "items", func(job object) bool {
		// A job nobody has is on no worker's page, so it needs the Jobs switch.
		return text(job, "status") == status && text(job, "closed_as") != "dropped" && !a.hidden(text(job, "id")) &&
			(a.Index.Jobs || text(job, "worker_id") != "")
	})
	return nil
}

// trimOverview keeps the counts to what the other pages would show: pull
// requests of a public repository, and jobs when the Jobs switch is on.
func trimOverview(ctx context.Context, s *Service, a access, _ *http.Request, in object) error {
	if !a.RepositoryPublic {
		delete(in, "pulls")
	}
	jobs := 0
	if a.Index.Jobs {
		rows, err := s.store.DB().QueryContext(ctx, `SELECT id FROM jobs WHERE project_id=? AND status='active'`, a.ProjectID)
		if err != nil {
			return unavailable()
		}
		defer rows.Close()
		for rows.Next() {
			var id string
			if err := rows.Scan(&id); err != nil {
				return unavailable()
			}
			if !a.hidden(id) {
				jobs++
			}
		}
		if rows.Err() != nil {
			return unavailable()
		}
	}
	in["active_jobs"] = json.Number(strconv.Itoa(jobs))
	entries := append(list(in, "areas"), list(in, "pieces")...)
	if goal, ok := in["goal"].(object); ok {
		entries = append(entries, goal)
	}
	for _, entry := range entries {
		keep(entry, "phases", func(phase object) bool { return phase["archived"] != true })
	}
	return nil
}

func trimChanges(_ context.Context, _ *Service, a access, _ *http.Request, in object) error {
	sent := len(list(in, "items"))
	keep(in, "items", func(change object) bool { return !a.hidden(text(change, "job_id")) })
	if len(list(in, "items")) < sent {
		// "Older ones are left out" under a short list would say some are hidden.
		delete(in, "truncated")
	}
	return nil
}

// trimFindings keeps the text of a finding only where its switch allows it, and
// of a CLI finding only once a commit fixed it.
func trimFindings(_ context.Context, _ *Service, a access, _ *http.Request, in object) error {
	run, _ := in["run"].(object)
	channel := text(run, "channel")
	if channel == "hosted" && !a.Index.HostedFindings || channel == "cli" && !a.Index.CLIFindings || channel != "hosted" && channel != "cli" {
		return notFound()
	}
	for _, finding := range list(in, "findings") {
		// A finding passed to another PR counts as fixed once that PR fixed it.
		if route, ok := finding["route"].(object); ok && text(finding, "disposition") == "routed" && text(route, "disposition") == "accepted" && text(route, "fix_sha") != "" {
			finding["disposition"], finding["fix_sha"], finding["resolved_at"] = "accepted", route["fix_sha"], route["fixed_at"]
		}
		if channel == "cli" && (text(finding, "disposition") != "accepted" || text(finding, "fix_sha") == "") {
			finding["title"], finding["detail"], finding["fix_sha"], finding["resolved_at"] = "", "", "", ""
		}
	}
	return nil
}

// visibleWorkers are those with a role or a job that a visitor can see.
func (s *Service) visibleWorkers(ctx context.Context, a access) (map[string]bool, error) {
	out := map[string]bool{}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	rows, err := s.store.DB().QueryContext(ctx, `SELECT worker_id,id FROM jobs WHERE project_id=?1 AND status IN ('active','blocked') AND worker_id IS NOT NULL
UNION ALL SELECT pr.worker_id,'' FROM project_roles pr WHERE pr.project_id=?1 AND pr.worker_id IS NOT NULL AND ?2
 AND NOT EXISTS(SELECT 1 FROM worker_retirements wr WHERE wr.project_id=pr.project_id AND wr.worker_id=pr.worker_id)`, a.ProjectID, a.Index.Workers)
	if err != nil {
		return nil, unavailable()
	}
	defer rows.Close()
	for rows.Next() {
		var worker, job string
		if err := rows.Scan(&worker, &job); err != nil {
			return nil, unavailable()
		}
		if job == "" || !a.hidden(job) {
			out[worker] = true
		}
	}
	if rows.Err() != nil {
		return nil, unavailable()
	}
	return out, nil
}

func trimWorkers(_ context.Context, _ *Service, a access, _ *http.Request, in object) error {
	visible, err := a.workers()
	if err != nil {
		return err
	}
	keep(in, "items", func(worker object) bool { return visible[text(worker, "id")] })
	return nil
}

func trimWorker(_ context.Context, _ *Service, a access, _ *http.Request, in object) error {
	visible, err := a.workers()
	if err != nil {
		return err
	}
	if !visible[text(in, "id")] {
		return notFound()
	}
	return nil
}

func trimRoles(_ context.Context, _ *Service, _ access, _ *http.Request, in object) error {
	keep(in, "items", func(role object) bool { return text(role, "state") == "held" })
	return nil
}

func notFound() error {
	return core.Fail("not_found", "Visitors can't open this page.", http.StatusNotFound)
}
func unavailable() error {
	return core.Fail("overloaded", "This page is busy. Try again in a moment.", http.StatusServiceUnavailable)
}

type Service struct {
	store        *core.Store
	routes       http.Handler
	repositories *repositories
	copies       copies
	turns        turns
}

// New answers visitors from routes, the same handler that serves signed-in
// people. Without repository, PR pages stay off.
func New(store *core.Store, routes http.Handler, repository RepositoryPublic) *Service {
	return &Service{store: store, routes: routes, turns: newTurns(),
		repositories: &repositories{read: repository, now: time.Now, answers: map[string]*repositoryAnswer{}},
		copies:       copies{now: time.Now, items: map[string]*answer{}}}
}

func (s *Service) Register(mux apiroutes.Registrar) {
	apiroutes.Public(mux).HandleFunc("GET "+base, s.index)
	for _, allowed := range reads {
		apiroutes.Public(mux).HandleFunc("GET "+base+"/"+allowed.path, func(w http.ResponseWriter, r *http.Request) { s.serve(w, r, allowed) })
	}
}

func (s *Service) access(r *http.Request) (access, error) {
	found, err := publicsite.ReadVisitorAccess(r.Context(), s.store, r.PathValue("slug"))
	if err != nil {
		return access{}, err
	}
	on := found.Visitors
	out := access{VisitorAccess: found, Index: Index{Slug: found.Slug, Project: on.Project, Changes: on.Changes, Jobs: on.Jobs, Workers: on.Workers}}
	out.RepositoryPublic = (on.Reviews || on.Project) && s.repositories.public(r.Context(), found.Repository, found.RepositoryID)
	if on.Reviews && out.RepositoryPublic {
		out.Index.Repository, out.Index.Reviews = found.Repository, true
		out.Index.HostedFindings, out.Index.CLIFindings = on.HostedFindings, on.CLIFindings
	}
	return out, nil
}

func (s *Service) index(w http.ResponseWriter, r *http.Request) {
	w = core.ForVisitor(w)
	w.Header().Set("Cache-Control", "no-store")
	_, err := core.QueryKeys(r, "validation_failed")
	var allowed access
	if err == nil {
		allowed, err = s.access(r)
	}
	if err != nil {
		core.WriteError(w, err)
		return
	}
	core.WriteJSON(w, http.StatusOK, allowed.Index)
}

func (s *Service) serve(w http.ResponseWriter, r *http.Request, wanted read) {
	w = core.ForVisitor(w)
	w.Header().Set("Cache-Control", "no-store")
	query, err := core.QueryKeys(r, "validation_failed", wanted.queries...)
	if err == nil && len(r.URL.RawQuery) > 12<<10 {
		err = core.Fail("validation_failed", "Use a shorter request.", http.StatusBadRequest)
	}
	var allowed access
	if err == nil {
		allowed, err = s.access(r)
	}
	if err == nil && !wanted.allowed(allowed, r) {
		err = notFound()
	}
	if err == nil && !strings.HasPrefix(wanted.path, "reviews/") {
		allowed.shown, err = s.shownJobs(r.Context(), allowed.ProjectID)
	}
	var body []byte
	if err == nil {
		body, err = s.answer(r, wanted, allowed, query)
	}
	if err != nil {
		core.WriteError(w, err)
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	_, _ = w.Write(body)
}

// realWorker puts the worker's own ID back where the visitor's request names a
// worker. One that visitors can't see answers like one that doesn't exist.
func (s *Service) realWorker(r *http.Request, allowed access, query url.Values) (*http.Request, url.Values, error) {
	inPath, inQuery := r.PathValue("worker_id"), query.Get("worker_id")
	if inPath == "" && inQuery == "" {
		return r, query, nil
	}
	visible, err := s.visibleWorkers(r.Context(), allowed)
	if err != nil {
		return nil, nil, err
	}
	clean := filter{s.store, allowed.Index.Slug}
	for id := range visible {
		switch clean.alias(id) {
		case inPath:
			r = r.Clone(r.Context())
			r.SetPathValue("worker_id", id)
			return r, query, nil
		case inQuery:
			r, query = r.Clone(r.Context()), cloneQuery(query)
			query.Set("worker_id", id)
			r.URL.RawQuery = query.Encode()
			return r, query, nil
		}
	}
	return nil, nil, notFound()
}

// answer returns the kept copy, or reads the page once for everyone waiting.
func (s *Service) answer(r *http.Request, wanted read, allowed access, query url.Values) ([]byte, error) {
	r, query, err := s.realWorker(r, allowed, query)
	if err != nil {
		return nil, err
	}
	path, err := wanted.target(r)
	if err != nil {
		return nil, err
	}
	var from place
	if wanted.item != "" {
		if from, err = s.place(r, wanted); err != nil {
			return nil, err
		}
		query = cloneQuery(query)
		query.Del("limit")
		query.Del("cursor")
	}
	// The switches and the shown jobs are part of the key, so turning one off or
	// hiding a job takes effect at once.
	state, err := json.Marshal([]any{allowed.ProjectID, allowed.Revision, allowed.Index, allowed.RepositoryPublic, allowed.shown.sum, path, query.Encode()})
	if err != nil {
		return nil, err
	}
	sum := sha256.Sum256(state)
	key := hex.EncodeToString(sum[:])
	kept, mine := s.copies.claim(key)
	if mine {
		turn, ok := s.turns.join(visitorOf(r))
		if !ok {
			s.copies.finish(key, kept, content{}, unavailable())
			return nil, unavailable()
		}
		// The read outlives a visitor who leaves, because others may be waiting.
		ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), readWait)
		request := r.Clone(ctx)
		go func() {
			defer cancel()
			defer turn.leave()
			found, err := content{}, unavailable()
			if turn.wait(ctx) {
				found, err = s.fill(request, wanted, allowed, path, query)
				if err == nil {
					err = s.checkFill(request, allowed)
				}
			}
			s.copies.finish(key, kept, found, err)
		}()
	}
	select {
	case <-kept.ready:
		if kept.err != nil || wanted.item == "" {
			return kept.page.body, kept.err
		}
		return s.part(kept.page.items, from)
	case <-r.Context().Done():
		return nil, unavailable()
	}
}

// A page may have waited in the queue or crossed several read transactions.
// Discard it if it could have read new data under old permissions. Revisions
// catch a job hidden and shown again during the read, but ordinary edits
// after a completed read still share the same short-lived copy.
func (s *Service) checkFill(r *http.Request, before access) error {
	after, err := s.access(r)
	if err != nil {
		return err
	}
	if before.VisitorAccess != after.VisitorAccess || before.Index != after.Index || before.RepositoryPublic != after.RepositoryPublic {
		return notFound()
	}
	if before.shown.ids != nil {
		shown, err := s.shownJobs(r.Context(), before.ProjectID)
		if err != nil || shown.sum != before.shown.sum || shown.versions != before.shown.versions {
			return unavailable()
		}
	}
	return nil
}

func (s *Service) fill(r *http.Request, wanted read, allowed access, path string, query url.Values) (found content, err error) {
	defer func() {
		if recover() != nil {
			found, err = content{}, unavailable()
		}
	}()
	// A list can require ten signed-in pages. Keep one set of worker
	// decisions for this fill, separate from the incoming alias check.
	allowed.workers = sync.OnceValues(func() (map[string]bool, error) {
		return s.visibleWorkers(r.Context(), allowed)
	})
	if wanted.item != "" {
		found.items, err = s.whole(r, wanted, allowed, path, query)
		return found, err
	}
	query = cloneQuery(query)
	if sealed := query.Get("cursor"); sealed != "" {
		cursor, err := s.store.OpenVisitorCursor(sealed)
		if err != nil {
			return content{}, err
		}
		query.Set("cursor", cursor)
	}
	value, err := s.ask(r, wanted, allowed, path, query)
	if err != nil {
		return content{}, err
	}
	out, err := filter{s.store, allowed.Index.Slug}.object(value, wanted.shape)
	if err != nil {
		return content{}, unavailable()
	}
	found.body, err = json.Marshal(out)
	return found, err
}

// ask reads one signed-in page and drops what visitors may not know about.
func (s *Service) ask(r *http.Request, wanted read, allowed access, path string, query url.Values) (object, error) {
	target := "/api/v1/projects/" + url.PathEscape(allowed.ProjectID) + "/" + path
	if len(query) > 0 {
		target += "?" + query.Encode()
	}
	// A new request: nothing the visitor sent, headers included, goes along.
	inner, err := http.NewRequestWithContext(core.WithVisitor(r.Context(), allowed.ProjectID), http.MethodGet, target, nil)
	if err != nil {
		return nil, notFound()
	}
	for name, value := range wanted.headers {
		inner.Header.Set(name, value)
	}
	response := &capture{header: http.Header{}}
	s.routes.ServeHTTP(core.ForVisitor(response), inner)
	if response.overflow {
		return nil, unavailable()
	}
	if response.status != http.StatusOK {
		return nil, publicFailure(response.status)
	}
	value, err := decodeObject(response.body.Bytes())
	if err != nil {
		return nil, unavailable()
	}
	if wanted.trim != nil {
		if err := wanted.trim(r.Context(), s, allowed, r, value); err != nil {
			return nil, err
		}
	}
	return value, nil
}

// publicFailure keeps the kind of failure and none of its private wording.
func publicFailure(status int) error {
	switch {
	case status == http.StatusNotFound || status == http.StatusForbidden || status == http.StatusUnauthorized:
		return notFound()
	case status == http.StatusConflict:
		return core.Fail("resync_required", "This page changed. Read it again.", status)
	case status >= 400 && status < 500 && status != http.StatusTooManyRequests:
		return core.Fail("validation_failed", "Visitors can't ask for that.", http.StatusBadRequest)
	}
	return unavailable()
}

func cloneQuery(in url.Values) url.Values {
	out := make(url.Values, len(in))
	for name, values := range in {
		out[name] = slices.Clone(values)
	}
	return out
}

type capture struct {
	header   http.Header
	status   int
	body     bytes.Buffer
	overflow bool
}

func (c *capture) Header() http.Header { return c.header }
func (c *capture) WriteHeader(status int) {
	if c.status == 0 {
		c.status = status
	}
}
func (c *capture) Write(data []byte) (int, error) {
	c.WriteHeader(http.StatusOK)
	if c.body.Len()+len(data) > answerBytes {
		c.overflow = true
		return 0, errors.New("the answer is too large for visitors")
	}
	return c.body.Write(data)
}
