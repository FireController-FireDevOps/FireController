package search

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode"

	"github.com/FireController-FireDevOps/FireController/internal/core"
	"github.com/FireController-FireDevOps/FireController/internal/fixturestore"
	"github.com/FireController-FireDevOps/FireController/internal/jobs"
	"github.com/FireController-FireDevOps/FireController/internal/reviews"
)

type fixture struct {
	t     *testing.T
	store *core.Store
	dir   string
	index *Index
	mux   *http.ServeMux
	admin string
}

// Two projects, each with its own reader; the administrator writes.
func newFixture(t *testing.T) *fixture {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "private")
	store := fixturestore.Open(t, dir, "search", jobs.EnsureSchema, reviews.EnsureSchema)
	token, err := os.ReadFile(filepath.Join(dir, "bootstrap-admin.token"))
	if err != nil {
		t.Fatal(err)
	}
	f := &fixture{t: t, store: store, dir: dir, mux: http.NewServeMux(), admin: strings.TrimSpace(string(token))}
	for i, project := range []string{"one", "two"} {
		sum := sha256.Sum256([]byte(readerToken(project)))
		for _, statement := range []struct {
			sql  string
			args []any
		}{
			{`INSERT INTO projects(id,name,github_repository_id,repository) VALUES(?,?,?,?)`, []any{"project_" + project, project, 700 + i, "owner/" + project}},
			{`INSERT INTO workers(id,project_id,name) VALUES(?,?,'Worker')`, []any{"worker_" + project, "project_" + project}},
			{`INSERT INTO credentials(id,principal_id,token_sha256,is_admin,revoked) VALUES(?,?,?,0,0)`, []any{"credential_" + project, "principal_" + project, hex.EncodeToString(sum[:])}},
			{`INSERT INTO grants(credential_id,project_id,can_read,can_write) VALUES(?,?,1,0)`, []any{"credential_" + project, "project_" + project}},
		} {
			if _, err := store.DB().Exec(statement.sql, statement.args...); err != nil {
				t.Fatal(err)
			}
		}
	}
	f.index = New(store, dir)
	jobs.Register(f.mux, store)
	reviews.Register(f.mux, store)
	f.index.Register(f.mux)
	if err := f.index.open(t.Context()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { f.index.close() })
	f.must(f.index.compare(t.Context()))
	return f
}

func readerToken(project string) string { return "search-reader-token-0000000000-" + project }

func (f *fixture) must(err error) {
	f.t.Helper()
	if err != nil {
		f.t.Fatal(err)
	}
}

func (f *fixture) call(method, path, token string, body any) *httptest.ResponseRecorder {
	raw, _ := json.Marshal(body)
	r := httptest.NewRequest(method, "/api/v1/projects/"+path, strings.NewReader(string(raw)))
	r.Header.Set("Authorization", "Bearer "+token)
	r.Header.Set("Idempotency-Key", core.NewID("key"))
	r.Header.Set("X-FC-Instance", f.store.InstanceID())
	r.Header.Set("X-FC-Worker", "worker_"+strings.TrimPrefix(strings.Split(path, "/")[0], "project_"))
	w := httptest.NewRecorder()
	f.mux.ServeHTTP(w, r)
	return w
}

func (f *fixture) write(method, path string, body any) string {
	f.t.Helper()
	w := f.call(method, path, f.admin, body)
	var out struct {
		ID string `json:"id"`
	}
	if w.Code/100 != 2 || json.Unmarshal(w.Body.Bytes(), &out) != nil {
		f.t.Fatalf("%s %s: %d %s", method, path, w.Code, w.Body)
	}
	return out.ID
}

func (f *fixture) search(project, query, rest string) Results {
	f.t.Helper()
	w := f.call("GET", "project_"+project+"/search?q="+url.QueryEscape(query)+rest, readerToken(project), nil)
	var out Results
	if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &out) != nil {
		f.t.Fatalf("search %q: %d %s", query, w.Code, w.Body)
	}
	return out
}

func (f *fixture) job(project, title, brief string) string {
	return f.write("POST", "project_"+project+"/jobs", map[string]any{"title": title, "brief": brief, "worker_id": "worker_" + project, "status": "active"})
}

func (f *fixture) note(project, body string) string {
	return f.write("POST", "project_"+project+"/notes", map[string]any{"worker_id": "worker_" + project, "job_id": "", "phase": "", "kind": "source", "body": body})
}

func review(revision int64, run string, detail string, more ...reviews.PullInput) reviews.ObservationRequest {
	pull := reviews.PullInput{Number: 3438, Title: "Reviewed", State: "open", HeadSHA: strings.Repeat("a", 40), BaseRef: "main", BaseSHA: strings.Repeat("b", 40), CIState: "success", Mergeability: "mergeable",
		Runs: []reviews.RunInput{{SourceRunID: run, Channel: "cli", HeadSHA: strings.Repeat("a", 40), Reviewer: "Reviewer", Scope: "patch", Outcome: "completed", Attributable: true, Complete: true,
			StartedAt: "2026-01-01T00:00:00Z", FinishedAt: "2026-01-01T00:01:00Z", Found: 1, CoverageLimits: []string{},
			Findings: []reviews.Finding{{SourceFindingID: "finding", Title: "Guard the frobnicator", Detail: detail, Severity: "high", Disposition: "rejected", DecisionReason: "Impossible zanzibar data", Actor: "worker", DecidedAt: "2026-01-02T00:00:00Z"}}}}}
	return reviews.ObservationRequest{ExpectedRevision: &revision, RepositoryID: 700, Source: "test-import", ObservedAt: time.Now().UTC().Format(time.RFC3339Nano), Queue: append([]reviews.PullInput{pull}, more...)}
}

func TestSearchFindsEachKindAndFollowsChanges(t *testing.T) {
	f := newFixture(t)
	job := f.job("one", "Offsite lease wait", "Deploys wait for the **quokka** lease.")
	note := f.note("one", "# Lease facts\nThe batch holds the lease for an hour.")
	f.write("POST", "project_one/reviews/observations", review(0, "run", "A lease can outlive <b>its</b> owner."))
	f.must(f.index.follow(t.Context()))

	all := f.search("one", "lease", "")
	if all.Counts != (Counts{1, 1, 1}) || len(all.Items) != 3 || all.Indexing || all.HasMore {
		t.Fatalf("overview: %+v", all)
	}
	if got := all.Items[0]; got.Kind != "job" || got.ID != job || got.Field != "brief" || got.Snippet != "Deploys wait for the quokka lease." || got.Status != "active" {
		t.Errorf("job: %+v", got)
	}
	if got := all.Items[1]; got.Kind != "note" || got.ID != note || got.Title != "Lease facts" || got.Snippet != "The batch holds the lease for an hour." {
		t.Errorf("note: %+v", got)
	}
	if got := all.Items[2]; got.Kind != "finding" || got.Finding == nil || *got.Finding != 0 || got.PullNumber != 3438 || got.Status != "rejected" || got.Snippet != "A lease can outlive its owner." {
		t.Errorf("finding: %+v", got)
	}
	for query, want := range map[string]Counts{
		job:                           {1, 0, 0},
		"frob zanz":                   {0, 0, 1}, // Word starts, title with decision.
		"#3438 " + "guard":            {0, 0, 1},
		strings.Repeat("a", 12):       {0, 0, 1}, // Start of the head SHA.
		`"holds the lease"`:           {0, 1, 0},
		`"the holds lease"`:           {0, 0, 0},
		`lease" OR job NOT * ( ^ {x}`: {0, 0, 0}, // Never read as syntax.
	} {
		if got := f.search("one", query, "").Counts; got != want {
			t.Errorf("%q: %+v, want %+v", query, got, want)
		}
	}

	// Old progress stays findable after it is replaced, and says so.
	for i, summary := range []string{"Tried the wombat fix.", "Shipped the final fix."} {
		f.write("PATCH", "project_one/jobs/"+job, map[string]any{"expected_revision": i + 1, "progress": map[string]any{"summary": summary}})
	}
	f.write("PATCH", "project_one/notes/"+note, map[string]any{"expected_revision": 1, "body": "Rewritten about otters."})
	f.must(f.index.follow(t.Context()))
	if got := f.search("one", "offsite wombat", "").Items; len(got) != 1 || got[0].ID != job || got[0].Field != "earlier_progress" || got[0].Snippet != "Tried the wombat fix." {
		t.Errorf("earlier progress: %+v", got)
	}
	if got := f.search("one", "shipped", "").Items; len(got) != 1 || got[0].Field != "progress" {
		t.Errorf("current progress: %+v", got)
	}
	if got := f.search("one", "otter", "").Counts; got != (Counts{0, 1, 0}) {
		t.Errorf("edited note: %+v", got)
	}
	if got := f.search("one", "batch holds", ""); got.Counts != (Counts{}) {
		t.Errorf("replaced words still match: %+v", got)
	}
	// A run whose finding text changes is read again.
	f.write("POST", "project_one/reviews/observations", review(1, "run", "The capybara outlives its owner."))
	f.must(f.index.follow(t.Context()))
	if got := f.search("one", "capybara", "").Counts; got != (Counts{0, 0, 1}) {
		t.Errorf("changed finding: %+v", got)
	}
}

func TestSearchUsesModernSeparatorsForIndexedAndCurrentText(t *testing.T) {
	f := newFixture(t)
	job := f.job("one", "Emoji-bound words", "🤔retry🚀deploy then café and Ꭰ, ᎠꭰᏰ, 雪山路")
	note := f.note("one", "Current note\nretry deploy")
	f.must(f.index.follow(t.Context()))
	for _, query := range []string{"retry", "🤔retry", "retr", `"retry deploy"`, `"🤔retry🚀deploy"`, "deploy cafe", "Ꭰ", "Ꭰꭰ", "雪山"} {
		got := f.search("one", query, "&kind=job")
		if got.Counts.Job != 1 || len(got.Items) != 1 || got.Items[0].ID != job || !strings.Contains(got.Items[0].Snippet, "🤔retry🚀deploy") {
			t.Errorf("indexed %q: %+v", query, got)
		}
	}
	if got := f.search("one", `"deploy retry"`, "&kind=job"); got.Counts.Job != 0 {
		t.Errorf("wrong phrase order matched: %+v", got)
	}
	if w := f.call("GET", "project_one/search?q="+url.QueryEscape("🤔🚀"), readerToken("one"), nil); w.Code != http.StatusBadRequest {
		t.Errorf("emoji-only query: %d %s", w.Code, w.Body)
	}
	// The candidate comes from the old indexed text. The current read must
	// still find the same phrase in the changed body, without index following.
	f.write("PATCH", "project_one/notes/"+note, map[string]any{"expected_revision": 1, "body": "Current note\n🤔retry🚀deploy"})
	if got := f.search("one", `"retry deploy"`, "&kind=note"); got.Counts.Note != 1 || len(got.Items) != 1 || got.Items[0].ID != note || got.Items[0].Snippet != "🤔retry🚀deploy" {
		t.Errorf("stale candidate revalidation: %+v", got)
	}
	f.write("PATCH", "project_one/notes/"+note, map[string]any{"expected_revision": 2, "body": "retry\n🤔deploy"})
	if got := f.search("one", `"retry deploy"`, "&kind=note"); got.Counts.Note != 1 || len(got.Items) != 0 {
		t.Errorf("phrase crossed indexed columns: %+v", got)
	}
}

func TestUnquotedPunctuationTermsMatchIndependently(t *testing.T) {
	f := newFixture(t)
	reversed := f.job("one", "Betamax independent", "Alphabet later, ΟΣΑ before café")
	phrase := f.job("one", "Phrase", "alpha beta, cafe ΟΣ, 7 雪 e")
	onlyLong := f.job("one", "Long", "70 雪山 étude")
	f.must(f.index.follow(t.Context()))

	for _, query := range []string{"alpha-beta", "alpha—beta", "alpha🚀beta", `"alpha-beta`, "alpha\u0085beta", "alpha\ufeffbeta", "cafÉ—ος"} {
		got := f.search("one", query, "&kind=job")
		ids := make([]string, 0, len(got.Items))
		for _, item := range got.Items {
			ids = append(ids, item.ID)
		}
		if got.Counts.Job != 2 || !slices.Contains(ids, reversed) || !slices.Contains(ids, phrase) {
			t.Errorf("%q: %+v", query, got)
		}
	}
	for _, query := range []string{`"alpha-beta"`, `"cafe ΟΣ"`, "7", "雪", "e\u0301"} {
		got := f.search("one", query, "&kind=job")
		if got.Counts.Job != 1 || len(got.Items) != 1 || got.Items[0].ID != phrase {
			t.Errorf("exact %q: %+v (long-only record %s)", query, got, onlyLong)
		}
	}
	if _, ok := parseQuery(strings.Repeat("a-", 12) + "a"); ok {
		t.Fatal("punctuation-separated terms bypassed the 12-term bound")
	}
	if terms, ok := parseQuery(`"alpha-beta"`); !ok || len(terms) != 1 || !terms[0].phrase || terms[0].prefix() {
		t.Fatalf("closed phrase lost exact grouping: %+v", terms)
	}
}

func TestSearchStaysInsideTheProject(t *testing.T) {
	f := newFixture(t)
	mine := f.job("one", "Shared word", "Mine")
	for i := range 30 {
		f.job("two", fmt.Sprintf("Shared word %d", i), "Theirs")
	}
	f.must(f.index.follow(t.Context()))
	if got := f.search("one", "shared", ""); got.Counts != (Counts{Job: 1}) || len(got.Items) != 1 || got.Items[0].ID != mine {
		t.Fatalf("one project's search showed another: %+v", got)
	}
	path := "project_two/search?q=shared"
	if w := f.call("GET", path, readerToken("one"), nil); w.Code != http.StatusForbidden || strings.Contains(w.Body.String(), "Theirs") {
		t.Fatalf("another project's reader: %d %s", w.Code, w.Body)
	}
	// A previously admitted scope must still recheck current access, even when
	// the index supplies no hits.
	request := httptest.NewRequest("GET", "/api/v1/projects/project_two/search", nil)
	request.SetPathValue("project_id", "project_two")
	request.Header.Set("Authorization", "Bearer "+readerToken("two"))
	scope, err := f.store.Scope(request, "read")
	f.must(err)
	// Access is checked again at the read, after the index answers.
	if _, err := f.store.DB().Exec(`UPDATE credentials SET revoked=1 WHERE id='credential_two'`); err != nil {
		t.Fatal(err)
	}
	if w := f.call("GET", path, readerToken("two"), nil); w.Code != http.StatusUnauthorized {
		t.Fatalf("revoked reader: %d %s", w.Code, w.Body)
	}

	if out, err := f.index.Search(t.Context(), scope, "absentword", "", 0, ""); err == nil || len(out.Items) != 0 || out.Counts != (Counts{}) {
		t.Fatalf("revoked zero-hit scope: %+v, %v", out, err)
	}

	seen, cursor := map[string]bool{}, ""
	if _, err := f.store.DB().Exec(`UPDATE credentials SET revoked=0 WHERE id='credential_two'`); err != nil {
		t.Fatal(err)
	}
	for page := 0; ; page++ {
		got := f.search("two", "shared", "&kind=job&limit=12&cursor="+url.QueryEscape(cursor))
		for _, item := range got.Items {
			seen[item.ID] = true
		}
		if cursor = got.Cursor; !got.HasMore {
			if page != 2 {
				t.Errorf("stopped on page %d", page)
			}
			break
		}
	}
	if len(seen) != 30 {
		t.Errorf("paging showed %d of 30 jobs", len(seen))
	}
	first := f.search("two", "shared", "&kind=job&limit=12")
	for _, query := range []string{"", "%20", "%2B%2B", strings.Repeat("a%20", 13), "shared&kind=message", "shared&limit=101", "shared&limit=0", "other&kind=job&cursor=" + url.QueryEscape(first.Cursor)} {
		if w := f.call("GET", "project_two/search?q="+query, readerToken("two"), nil); w.Code != http.StatusBadRequest {
			t.Errorf("%q: %d %s", query, w.Code, w.Body)
		}
	}
}

func TestIndexNeverShowsRemovedTextAndRepairsItself(t *testing.T) {
	f := newFixture(t)
	job := f.job("one", "Kept", "Kept brief")
	note := f.note("one", "Removed platypus note")
	f.write("PATCH", "project_one/jobs/"+job, map[string]any{"expected_revision": 1, "progress": map[string]any{"summary": "Pruned platypus progress"}})
	f.must(f.index.follow(t.Context()))
	if got := f.search("one", "platypus", "").Counts; got != (Counts{1, 1, 0}) {
		t.Fatalf("before removal: %+v", got)
	}
	// Retention and project deletion remove rows without an event.
	for _, statement := range []string{`DELETE FROM job_progress_history WHERE summary LIKE '%platypus%'`, `DELETE FROM note_revisions`, `DELETE FROM notes`} {
		if _, err := f.store.DB().Exec(statement); err != nil {
			t.Fatal(err)
		}
	}
	if got := f.search("one", "platypus", ""); len(got.Items) != 0 {
		t.Errorf("a removed record was shown: %+v", got)
	}
	f.must(f.index.compare(t.Context()))
	if got := f.search("one", "platypus", ""); got.Counts != (Counts{}) {
		t.Errorf("comparison kept %s: %+v", note, got)
	}

	// Another instance's file, and a damaged one, are rebuilt.
	for name, spoil := range map[string]func() error{
		"old tokenizer version": func() error {
			_, err := f.index.writer.Exec(`UPDATE state SET value=? WHERE key='identity'`, "2:"+f.store.InstanceID())
			f.index.close()
			return err
		},
		"other instance": func() error {
			_, err := f.index.writer.Exec(`UPDATE state SET value='1:instance_other' WHERE key='identity'`)
			f.index.close()
			return err
		},
		"damaged": func() error {
			f.index.close()
			return os.WriteFile(f.index.path, []byte(strings.Repeat("not a database ", 1000)), 0600)
		},
	} {
		f.must(spoil())
		if w := f.call("GET", "project_one/search?q=kept", readerToken("one"), nil); w.Code != http.StatusServiceUnavailable {
			t.Errorf("%s, closed: %d %s", name, w.Code, w.Body)
		}
		f.must(f.index.open(t.Context()))
		if got := f.search("one", "kept", ""); !got.Indexing {
			t.Errorf("%s: an empty index did not say it is incomplete: %+v", name, got)
		}
		f.must(f.index.compare(t.Context()))
		if got := f.search("one", "kept", ""); got.Counts != (Counts{Job: 1}) || got.Indexing {
			t.Errorf("%s was not rebuilt: %+v", name, got)
		}
	}
}

func TestRunFollowsCommits(t *testing.T) {
	f := newFixture(t)
	f.index.close()
	ctx, cancel := context.WithCancel(t.Context())
	done := f.index.Run(ctx)
	defer func() { cancel(); <-done }()
	f.job("one", "Echidna", "Arrives while running")
	deadline := time.Now().Add(30 * time.Second)
	for {
		w := f.call("GET", "project_one/search?q=echidna", readerToken("one"), nil)
		if w.Code == http.StatusOK && strings.Contains(w.Body.String(), "Arrives while running") {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("not indexed: %d %s", w.Code, w.Body)
		}
		time.Sleep(50 * time.Millisecond)
	}
	select {
	case <-done:
		t.Fatal("the index stopped")
	default:
	}
}

func TestSnippetShowsTheBestStretch(t *testing.T) {
	terms, ok := parseQuery(`backup lease`)
	if !ok {
		t.Fatal("query refused")
	}
	long := strings.Repeat("padding words here. ", 40)
	got, held := snippetFor("The lease was taken. "+long+"Then Ünïcode the backup kept its leases for an hour. "+long, terms)
	if held != 2 || !strings.HasPrefix(got, "…") || !strings.HasSuffix(got, "…") || !strings.Contains(got, "the backup kept its leases") || len([]rune(got)) > snippetRunes+2 {
		t.Fatalf("%d %q", held, got)
	}
	if got, held = snippetFor("Nothing here", terms); held != 0 || got != "Nothing here" {
		t.Fatalf("%d %q", held, got)
	}
}

// Compare the folded tokens with the actual pinned SQLite tokenizer, not a
// second hand-maintained expectation. Check every mapped Latin form and mark
// alongside tricky cases, including default mode's multi-accent exception,
// and every cased letter/number in the current Go Unicode table.
func TestWordFoldMatchesSQLiteUnicode61(t *testing.T) {
	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	for _, statement := range []string{
		`CREATE VIRTUAL TABLE words USING fts5(body,tokenize='unicode61')`,
		`CREATE VIRTUAL TABLE vocabulary USING fts5vocab(words,instance)`,
	} {
		if _, err := db.Exec(statement); err != nil {
			t.Fatal(err)
		}
	}
	inputs := []string{"café", "café", "étude", "ộ", "ộ", "ά", "ά", "ΟΣΑ", "ΟΣ", "ος", "ς", "a̸b", "́a", "á1́b", "雪", "a-b", "Ꭰ", "ꭰ", "Ᏸ", "ᏸ", "Ꭰꭰ", "µs", "μs", "ϐ", "ϑ", "ϕ", "ϖ", "ϰ", "ϱ", "ϵ", "ι", "Å"}
	for _, group := range latinFoldGroups {
		for _, r := range group {
			inputs = append(inputs, string(r))
		}
	}
	for r := rune(0x300); r <= 0x36f; r++ {
		inputs = append(inputs, "a"+string(r)+"b")
	}
	for r := rune(0); r <= unicode.MaxRune; r++ {
		if (unicode.IsLetter(r) || unicode.IsNumber(r)) && (unicode.SimpleFold(r) != r || unicode.ToLower(r) != r || unicode.ToUpper(r) != r) {
			inputs = append(inputs, string(r))
		}
	}
	for i, input := range inputs {
		if _, err := db.Exec(`INSERT INTO words(rowid,body) VALUES (?,?)`, i+1, input); err != nil {
			t.Fatal(err)
		}
	}
	rows, err := db.Query(`SELECT doc,term FROM vocabulary ORDER BY doc,offset`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	actual := make(map[int][]string)
	for rows.Next() {
		var doc int
		var token string
		if err := rows.Scan(&doc, &token); err != nil {
			t.Fatal(err)
		}
		actual[doc] = append(actual[doc], token)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	for i, input := range inputs {
		var folded []string
		for _, word := range splitWords(input) {
			folded = append(folded, word.text)
		}
		if !slices.Equal(folded, actual[i+1]) {
			t.Errorf("%q: Go %q, SQLite %q", input, folded, actual[i+1])
		}
	}
}

// Verify the actual FTS token stream, not just the prepared string. Exercise
// every ASCII byte (the no-copy fast path) and mixed text, including all cased
// letters and numbers supported by the current Go Unicode table.
func TestPreparedIndexWordsMatchQueryAndSnippetTokens(t *testing.T) {
	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	for _, statement := range []string{
		`CREATE VIRTUAL TABLE words USING fts5(body,` + ftsTokenizer + `)`,
		`CREATE VIRTUAL TABLE vocabulary USING fts5vocab(words,instance)`,
	} {
		if _, err := db.Exec(statement); err != nil {
			t.Fatal(err)
		}
	}
	inputs := []string{"", "🤔🚀", "🤔retry🚀deploy", "café🤔Ꭰ", "café", "ộ", "a̸b", "́a", "Ångström", "µs", "ι", "Ꭰꭰ", "A雪🤔B", "A\ue000B", "a\u200db", "a\ufe0fb", "a\U0001f3ffb"}
	for r := rune(0); r < 128; r++ {
		text := "Ab" + string(r) + "Cd"
		if got := indexText(text); got != text {
			t.Fatalf("ASCII fast path changed %q into %q", text, got)
		}
		inputs = append(inputs, text, "雪"+text+"🤔Z")
	}
	for r := rune(0); r <= unicode.MaxRune; r++ {
		if (unicode.IsLetter(r) || unicode.IsNumber(r)) && (unicode.SimpleFold(r) != r || unicode.ToLower(r) != r || unicode.ToUpper(r) != r) {
			inputs = append(inputs, "🤔"+string(r)+"🚀")
		}
	}
	tx, err := db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	for i, input := range inputs {
		if _, err := tx.Exec(`INSERT INTO words(rowid,body) VALUES (?,?)`, i+1, indexText(input)); err != nil {
			t.Fatal(err)
		}
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	rows, err := db.Query(`SELECT doc,term FROM vocabulary ORDER BY doc,offset`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	actual := make(map[int][]string)
	for rows.Next() {
		var doc int
		var token string
		if err := rows.Scan(&doc, &token); err != nil {
			t.Fatal(err)
		}
		actual[doc] = append(actual[doc], token)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	for i, input := range inputs {
		var want []string
		for _, word := range splitWords(input) {
			want = append(want, word.text)
		}
		if !slices.Equal(actual[i+1], want) {
			t.Errorf("%q: index %q, query/snippet %q", input, actual[i+1], want)
		}
	}
}

func TestUnicode61AliasSnippetMatchesFTSWords(t *testing.T) {
	for _, fixture := range []struct{ text, query string }{
		{"µs", "μs"}, {"μs", "µs"}, {"ι", "ι"}, {"ι", "ι"}, {"Ångström", "angstrom"},
	} {
		terms, ok := parseQuery(fixture.query)
		if !ok {
			t.Fatal(fixture.query)
		}
		got, held := snippetFor(strings.Repeat("padding words ", 40)+fixture.text, terms)
		if held != 1 || !strings.Contains(got, fixture.text) {
			t.Errorf("query %q did not find text %q: %q (%d)", fixture.query, fixture.text, got, held)
		}
	}
}

func TestCherokeeSearchPreservesUnicode61Case(t *testing.T) {
	f := newFixture(t)
	upper := f.job("one", "Upper Ꭰ", "")
	lower := f.job("one", "Lower ꭰ", "")
	f.must(f.index.follow(t.Context()))
	for _, query := range []struct{ word, want string }{{"Ꭰ", upper}, {"ꭰ", lower}} {
		got := f.search("one", query.word, "")
		if len(got.Items) != 1 || got.Items[0].ID != query.want {
			t.Errorf("search %q: got %+v, want only %s", query.word, got.Items, query.want)
		}
	}
}

func TestAccentSnippetAndSingleFoldedLetter(t *testing.T) {
	for _, input := range []string{"café closes", "café closes"} {
		terms, ok := parseQuery("cafe")
		if !ok {
			t.Fatal("query refused")
		}
		got, held := snippetFor(strings.Repeat("padding ", 60)+input, terms)
		if held != 1 || !strings.Contains(got, input) {
			t.Fatalf("lost original accent match: %q", got)
		}
	}
	for _, query := range []string{"é", "é"} {
		terms, ok := parseQuery(query)
		if !ok || len(terms) != 1 || terms[0].prefix() || match(terms) != `"e"` {
			t.Fatalf("folded letter enabled prefix: %q %+v", query, terms)
		}
	}
	terms, _ := parseQuery("étude")
	if got, held := snippetFor("Study étude now", terms); held != 1 || got != "Study étude now" {
		t.Fatal(got)
	}
}

func TestPlainTextOnlyRemovesCompleteLeadingTitle(t *testing.T) {
	for _, fixture := range []struct{ text, title, want string }{
		{"Deployment failed", "Deploy", "Deployment failed"},
		{"Deploy now", "Deploy", "now"},
		{"Deploy\nnow", "Deploy", "now"},
		{"Deploy", "Deploy", ""},
		{"Deployments", "Deploy", "Deployments"},
	} {
		if got := plainText(fixture.text, fixture.title); got != fixture.want {
			t.Errorf("%q / %q: got %q, want %q", fixture.text, fixture.title, got, fixture.want)
		}
	}
}

func TestRelativeIndexOpensTheCreatedFile(t *testing.T) {
	t.Chdir(t.TempDir())
	dir := filepath.Join("relative-data", "search-index")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "words.sqlite")
	reader, writer, err := openIndexFile(t.Context(), path, "relative-test")
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	defer writer.Close()
	value, err := readState(t.Context(), reader, "identity")
	if err != nil || value != indexVersion+":relative-test" {
		t.Fatalf("identity %q: %v", value, err)
	}
	var seq int
	var name, file string
	if err := reader.QueryRow(`PRAGMA database_list`).Scan(&seq, &name, &file); err != nil {
		t.Fatal(err)
	}
	want, err := filepath.Abs(path)
	if err != nil {
		t.Fatal(err)
	}
	// SQLite may canonicalize a platform temp symlink, so compare actual inodes.
	gotInfo, err := os.Stat(file)
	if err != nil {
		t.Fatal(err)
	}
	wantInfo, err := os.Stat(want)
	if err != nil || !os.SameFile(gotInfo, wantInfo) {
		t.Fatal("SQLite did not open the relative file created by the index")
	}
}

func TestSnippetWindowMeasuresRunes(t *testing.T) {
	terms, _ := parseQuery("alpha beta")
	got, held := snippetFor("alpha "+strings.Repeat("雪", 65)+" beta", terms)
	if held != 2 || !strings.Contains(got, "alpha") || !strings.Contains(got, "beta") {
		t.Fatalf("unicode snippet holds %d: %q", held, got)
	}
}

func TestStaleSearchRevalidatesAllTermsAndCurrentColumns(t *testing.T) {
	f := newFixture(t)
	note := f.write("POST", "project_one/notes", map[string]any{
		"worker_id": "worker_one", "job_id": "", "phase": "phasemarker", "kind": "source", "body": "Heading\nalpha beta café"})
	job := f.job("one", "Oldtitle", "Private brief")
	f.write("PATCH", "project_one/jobs/"+job, map[string]any{"expected_revision": 1, "progress": map[string]any{"summary": "retainedkeyword"}})
	f.write("POST", "project_one/reviews/observations", review(0, "run", "alpha beta"))
	f.must(f.index.follow(t.Context()))

	// Do not follow the index after writes. Counts intentionally describe its old view.
	f.write("PATCH", "project_one/notes/"+note, map[string]any{"expected_revision": 1, "body": "# alpha\nbeta café"})
	f.write("PATCH", "project_one/jobs/"+job, map[string]any{"expected_revision": 2, "title": "Newtitle", "status": "parked"})
	f.write("POST", "project_one/reviews/observations", review(1, "run", "alpha gamma"))
	for _, query := range []string{note, "worker_one", "phasemarker", "cafe beta", "caf bet", "alpha beta"} {
		got := f.search("one", query, "&kind=note")
		if len(got.Items) != 1 || got.Items[0].ID != note {
			t.Fatalf("current note %q: %+v", query, got)
		}
	}
	if got := f.search("one", `"alpha beta"`, "&kind=note"); len(got.Items) != 0 || got.Counts.Note != 1 {
		t.Fatalf("phrase no longer in one indexed column: %+v", got)
	}
	if got := f.search("one", job, "&kind=job"); len(got.Items) != 1 || got.Items[0].ID != job || got.Items[0].Status != "parked" {
		t.Fatalf("unchanged job ID after edit: %+v", got)
	}
	if got := f.search("one", "oldtitle retainedkeyword", "&kind=job"); len(got.Items) != 0 {
		t.Fatalf("old indexed progress title still matched: %+v", got)
	}
	if got := f.search("one", "retainedkeyword", "&kind=job"); len(got.Items) != 1 || got.Items[0].ID != job {
		t.Fatalf("retained progress lost: %+v", got)
	}
	if got := f.search("one", "alpha beta", "&kind=finding"); len(got.Items) != 0 {
		t.Fatalf("finding lost query term: %+v", got)
	}
	if got := f.search("one", "3438 guard", "&kind=finding"); len(got.Items) != 1 || got.Items[0].PullNumber != 3438 {
		t.Fatalf("unchanged finding metadata after edit: %+v", got)
	}
	f.write("PATCH", "project_one/notes/"+note, map[string]any{"expected_revision": 2, "body": "# alpha\ncafé gamma"})
	if got := f.search("one", "alpha beta", "&kind=note"); len(got.Items) != 0 || got.Counts.Note != 1 {
		t.Fatalf("note lost query term: %+v", got)
	}
}

// The live database on 22 Dec 2026, rounded up. The follower runs every few
// seconds and a search on every request, so neither may read whole tables.
func TestSearchStaysSmallAtRealSize(t *testing.T) {
	f := newFixture(t)
	f.write("POST", "project_one/reviews/observations", review(0, "run", "Seed"))
	job := f.job("one", "Real job", "Seed")
	tx, err := f.store.DB().Begin()
	f.must(err)
	defer tx.Rollback()
	const series = `WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i+1 FROM n WHERE i<%d) `
	const words = `'common word'||(i%%997)||' and rare'||i||' text '||printf('%%.*c',400,'x ')`
	for _, step := range []struct {
		rows int
		sql  string
	}{
		{400_000, `INSERT INTO events(project_id,event_type,resource_id,revision,actor_id,payload_json,created_at) SELECT 'project_one',CASE i%%3 WHEN 0 THEN 'message.sent' ELSE 'review.capture_observed' END,'past_'||i,1,'actor','{}','2026-01-01T00:00:00Z' FROM n`},
		{1_500, `INSERT INTO jobs(project_id,id,title,brief,worker_id,status,revision,created_at,updated_at) SELECT 'project_one','past_job_'||i,'Past job '||i,` + words + `,'worker_one','completed',1,'2026-01-01T00:00:00Z','2026-01-01T00:00:00Z' FROM n`},
		{15_000, `INSERT INTO job_progress_history(id,project_id,job_id,job_revision,actor_id,worker_id,summary,next,blocker,evidence_json,created_at) SELECT 'past_progress_'||i,'project_one','past_job_'||(1+i%%1500),1+i/1500,'actor','worker_one',` + words + `,'','','[]','2026-01-01T00:00:00Z' FROM n`},
		{2_000, `INSERT INTO notes(project_id,id,worker_id,job_id,phase,kind,body,status,status_reason,revision,created_at,updated_at) SELECT 'project_one','past_note_'||i,'worker_one',NULL,'','source',` + words + `,'pending','',1,'2026-01-01T00:00:00Z','2026-01-01T00:00:00Z' FROM n`},
		{5_000, `INSERT INTO review_run_versions(project_id,id,version_revision,pull_number,source,source_run_id,channel,head_sha,reviewer,scope,outcome,attributable,complete,started_at,finished_at,found,accepted,routed,finalized,fixed,coverage_limits_json) SELECT project_id,'past_run_'||i,version_revision,pull_number,source,'past_source_'||i,channel,head_sha,reviewer,scope,outcome,attributable,complete,started_at,finished_at,found,accepted,routed,finalized,fixed,coverage_limits_json FROM review_run_versions,n WHERE source_run_id='run'`},
		{5_000, `INSERT INTO review_run_memberships(project_id,id,start_revision,end_revision,version_revision,pull_number,run_order) SELECT project_id,'past_run_'||i,start_revision,NULL,version_revision,pull_number,run_order+i FROM review_run_memberships,n WHERE id=(SELECT id FROM review_run_versions WHERE source_run_id='run')`},
		{5_000, `INSERT INTO review_current_runs(project_id,id,start_revision,pull_number,run_order) SELECT project_id,'past_run_'||i,start_revision,pull_number,run_order+i FROM review_current_runs,n WHERE id=(SELECT id FROM review_run_versions WHERE source_run_id='run')`},
		{35_000, `INSERT INTO review_finding_texts(project_id,run_id,source_finding_id,text_revision,title,detail,severity) SELECT 'project_one','past_run_'||(1+i%%5000),'finding_'||i,1,'Past finding '||i,` + words + `,'low' FROM n`},
		{35_000, `INSERT INTO review_finding_versions(project_id,run_id,run_version_revision,pull_number,position,source_finding_id,text_revision,disposition,decision_reason,actor,decided_at,fix_sha,proof_note,resolved_at) SELECT 'project_one','past_run_'||(1+i%%5000),1,3438,i/5000,'finding_'||i,1,'rejected','No','actor','','','','' FROM n`},
	} {
		if _, err = tx.Exec(fmt.Sprintf(series+step.sql, step.rows)); err != nil {
			t.Fatal(step.sql[:60], err)
		}
	}
	f.must(tx.Commit())
	f.store.DB().SetMaxOpenConns(1)
	f.index.reader.SetMaxOpenConns(1)
	started := time.Now()
	f.must(f.index.compare(t.Context()))
	t.Logf("first pass over the records %s", time.Since(started).Round(time.Millisecond))
	var pages, pageSize int64
	f.must(f.index.reader.QueryRow("PRAGMA page_count").Scan(&pages))
	f.must(f.index.reader.QueryRow("PRAGMA page_size").Scan(&pageSize))
	t.Logf("logical index file size %d bytes (%d pages)", pages*pageSize, pages)

	revision := 1
	searching := func(query, rest string, want Counts) func() {
		return func() {
			if got := f.search("one", query, rest); got.Counts != want {
				t.Errorf("%q: %+v, want %+v", query, got.Counts, want)
			}
		}
	}
	for _, read := range []struct {
		name           string
		records, words int32
		run            func()
	}{
		{"nothing changed", 50, 50, func() { f.must(f.index.follow(t.Context())) }},
		{"one job changed", 200, 2000, func() {
			f.write("PATCH", "project_one/jobs/"+job, map[string]any{"expected_revision": revision, "progress": map[string]any{"summary": "Moved on"}})
			revision++
			f.must(f.index.follow(t.Context()))
		}},
		{"rare word", 200, 500, searching("rare14999", "", Counts{Job: 1, Finding: 1})},
		// Ranks every record, so only the side file may be read at length.
		{"word in every record", 1000, 150_000, searching("common", "&kind=finding&limit=20", Counts{Job: 1_500, Note: 2_000, Finding: 35_000})},
	} {
		started := time.Now()
		var words int32
		records := fixturestore.PagesRead(t, f.store.DB(), func() {
			words = fixturestore.PagesRead(t, f.index.reader, read.run)
		})
		t.Logf("%-22s %6d database pages %6d index pages %s", read.name, records, words, time.Since(started).Round(time.Microsecond))
		if records > read.records || words > read.words {
			t.Errorf("%s read %d database and %d index pages; its budget is %d and %d. It probably reads a whole table.", read.name, records, words, read.records, read.words)
		}
	}
}

// A side file may be disposable only after its custody is proved, never merely
// because an open operation failed.
func TestIndexRefusesUnsafeFiles(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Unix mode and symlink test")
	}
	for _, suffix := range []string{"", "-wal", "-shm"} {
		t.Run("symlink"+suffix, func(t *testing.T) {
			dir := filepath.Join(t.TempDir(), "search-index")
			if err := os.Mkdir(dir, 0700); err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(dir, "words.sqlite")
			target := filepath.Join(t.TempDir(), "unrelated")
			if err := os.WriteFile(target, []byte("keep"), 0600); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(target, path+suffix); err != nil {
				t.Fatal(err)
			}
			if _, _, err := openIndexFile(t.Context(), path, "fixture"); err == nil {
				t.Fatal("opened a symlink")
			}
			x := &Index{path: path}
			if err := x.remove(); err == nil {
				t.Fatal("disposed an unsafe path")
			}
			if value, err := os.ReadFile(target); err != nil || string(value) != "keep" {
				t.Fatal("unrelated target changed")
			}
		})
	}
	dir := filepath.Join(t.TempDir(), "search-index")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "words.sqlite")
	if err := os.WriteFile(path, []byte("keep"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, 0644); err != nil {
		t.Fatal(err)
	}
	if _, _, err := openIndexFile(t.Context(), path, "fixture"); err == nil {
		t.Fatal("opened shared index")
	}
	if err := (&Index{path: path}).remove(); err == nil {
		t.Fatal("removed shared index")
	}
}

func TestSearchRetainsRankedAlternatesForCurrentOwner(t *testing.T) {
	f := newFixture(t)
	job := f.job("one", "First job", "Kept platypus brief "+strings.Repeat("noise ", 250))
	f.write("PATCH", "project_one/jobs/"+job, map[string]any{"expected_revision": 1, "progress": map[string]any{"summary": "platypus platypus platypus platypus"}})
	other := f.job("one", "Second job", "Other platypus brief")
	f.note("one", "Platypus note")
	f.must(f.index.follow(t.Context()))
	var counts Counts
	terms, _ := parseQuery("platypus")
	hits, err := f.index.find(t.Context(), "project_one", match(terms), "job", 0, 1, &counts)
	f.must(err)
	if len(hits) != 2 || hits[0].owner != job || hits[0].source != sourceProgress || hits[1].owner != job || hits[1].source != sourceJob || counts != (Counts{Job: 2, Note: 1}) {
		t.Fatalf("expected matching progress to outrank the brief, preserving alternate: %+v %+v", hits, counts)
	}
	before := f.search("one", "platypus", "&kind=job&limit=1")
	if len(before.Items) != 1 || before.Items[0].ID != job || before.Items[0].Field != "progress" || !before.HasMore || before.Cursor == "" {
		t.Fatalf("owner rank or pagination changed: %+v", before)
	}
	_, err = f.store.DB().Exec("DELETE FROM job_progress_history WHERE project_id=? AND job_id=?", "project_one", job)
	f.must(err)
	// No event or compare: both documents are still indexed, but the best
	// document's authoritative progress row has been pruned.
	after := f.search("one", "platypus", "&kind=job&limit=1")
	if len(after.Items) != 1 || after.Items[0].ID != job || after.Items[0].Field != "brief" || !strings.Contains(after.Items[0].Snippet, "platypus") || after.Counts != before.Counts || after.Cursor != before.Cursor || !after.HasMore {
		t.Fatalf("alternate brief or owner cursor/count was lost: %+v", after)
	}
	next := f.search("one", "platypus", "&kind=job&limit=1&cursor="+url.QueryEscape(after.Cursor))
	if len(next.Items) != 1 || next.Items[0].ID != other || next.HasMore || next.Counts != after.Counts {
		t.Fatalf("alternate candidates consumed an owner page: %+v", next)
	}
}

func TestSearchCandidateBudgetRefusesRatherThanSilentlyDroppingAlternates(t *testing.T) {
	f := newFixture(t)
	// A stale index can retain many matching documents for one owner even
	// when the authoritative history has shrunk. Populate only synthetic
	// index metadata; no main-store writes or text can be returned from it.
	tx, err := f.index.writer.Begin()
	f.must(err)
	defer tx.Rollback()
	const series = "WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i+1 FROM n WHERE i<?) "
	_, err = tx.Exec(series+"INSERT INTO sources(id,project,source,key,revision,title_hash) SELECT i,'project_one','progress',CAST(i AS TEXT),0,'' FROM n", maxCandidates+1)
	f.must(err)
	_, err = tx.Exec("INSERT INTO docs(id,source_id,project,kind,owner,part) SELECT id,id,project,'job','synthetic-job',0 FROM sources")
	f.must(err)
	f.must(ensureProjectWords(t.Context(), tx, "project_one"))
	_, err = tx.Exec("INSERT INTO "+projectWords("project_one")+"(rowid,title,body,ids) SELECT id,?,'','' FROM docs", indexText("platypus"))
	f.must(err)
	f.must(tx.Commit())
	// Ranking this many rows can pass the time limit under the race detector,
	// and that refusal would hide the one tested here.
	f.index.limit = time.Minute
	response := f.call("GET", "project_one/search?q=platypus&kind=job&limit=1", readerToken("one"), nil)
	if response.Code != http.StatusBadRequest || !strings.Contains(response.Body.String(), "search_too_broad") {
		t.Fatalf("expected explicit bounded-candidate refusal: %d %s", response.Code, response.Body)
	}
}

// The representative must use the same stable tie-breaker as owner ranking.
func TestSearchGroupedTiesUseHighestDocumentAndKeepCandidateBudget(t *testing.T) {
	f := newFixture(t)
	tx, err := f.index.writer.Begin()
	f.must(err)
	defer tx.Rollback()
	f.must(ensureProjectWords(t.Context(), tx, "project_one"))
	_, err = tx.Exec(`INSERT INTO sources(id,project,source,key,revision,title_hash) VALUES
 (11,'project_one','job','first',1,''),(33,'project_one','job','other',3,''),
 (44,'project_one','progress','highest',4,''),(55,'project_one','progress','worse',5,''),
 (66,'project_one','note','note',6,'')`)
	f.must(err)
	_, err = tx.Exec(`INSERT INTO docs(id,source_id,project,kind,owner,part) VALUES
 (1,11,'project_one','job','one',0),(3,33,'project_one','job','two',0),
 (4,44,'project_one','job','one',0),(5,55,'project_one','job','one',0),
 (6,66,'project_one','note','note',0)`)
	f.must(err)
	_, err = tx.Exec("INSERT INTO " + projectWords("project_one") + "(rowid,title,body,ids) VALUES (1,'platypus','',''),(3,'platypus','',''),(4,'platypus','',''),(5,'','platypus',''),(6,'platypus','','')")
	f.must(err)
	f.must(tx.Commit())
	terms, _ := parseQuery("platypus")
	for _, tc := range []struct {
		offset, limit, budget int
		keys                  []string
		places                []int64
		overflow              bool
	}{
		{0, 2, 10, []string{"highest", "first", "worse", "other", "note"}, []int64{1, 1, 1, 2, 1}, false},
		{0, 1, 3, []string{"highest", "first", "worse", "note"}, []int64{1, 1, 1, 1}, false},
		{0, 1, 2, nil, nil, true},
		{1, 1, 1, []string{"highest", "other", "note"}, []int64{1, 2, 1}, false},
	} {
		rows, err := f.index.reader.QueryContext(t.Context(), strings.ReplaceAll(hitsSQL, "{{words}}", projectWords("project_one")), match(terms), "project_one", "job", tc.offset, tc.offset+tc.limit, tc.budget, tc.offset+tc.limit)
		f.must(err)
		var keys []string
		var places []int64
		var overflow bool
		var count Counts
		for rows.Next() {
			var h hit
			var total int64
			f.must(rows.Scan(&h.kind, &h.owner, &h.part, &h.place, &total, &h.source, &h.key, &h.revision))
			if h.kind == "" {
				overflow = true
				continue
			}
			keys = append(keys, h.key)
			places = append(places, h.place)
			switch h.kind {
			case "job":
				count.Job = total
			case "note":
				count.Note = total
			default:
				t.Fatalf("unexpected kind %q", h.kind)
			}
			if h.key == "highest" && (h.source != "progress" || h.revision != 4 || h.owner != "one") {
				t.Fatalf("mismatched representative source: %+v", h)
			}
		}
		f.must(rows.Err())
		f.must(rows.Close())
		if overflow != tc.overflow || !slices.Equal(keys, tc.keys) || !slices.Equal(places, tc.places) || !overflow && count != (Counts{Job: 2, Note: 1}) {
			t.Fatalf("page %+v: keys=%v places=%v overflow=%t counts=%+v", tc, keys, places, overflow, count)
		}
	}
}

// The database must refuse an over-budget page before exposing any alternate
// rows to the Go driver. Count-only representatives are outside that budget.
func TestSearchSQLCandidateBudgetCountsSelectedDocumentsBeforeEnumeration(t *testing.T) {
	f := newFixture(t)
	tx, err := f.index.writer.Begin()
	f.must(err)
	defer tx.Rollback()
	_, err = tx.Exec("INSERT INTO sources(id,project,source,key,revision,title_hash) VALUES (1,'project_one','job','1',0,''),(2,'project_one','progress','2',0,''),(3,'project_one','note','3',0,''),(4,'project_one','note','4',0,'')")
	f.must(err)
	_, err = tx.Exec("INSERT INTO docs(id,source_id,project,kind,owner,part) VALUES (1,1,'project_one','job','one',0),(2,2,'project_one','job','one',0),(3,3,'project_one','note','two',0),(4,4,'project_one','note','three',0)")
	f.must(err)
	f.must(ensureProjectWords(t.Context(), tx, "project_one"))
	_, err = tx.Exec("INSERT INTO "+projectWords("project_one")+"(rowid,title,body,ids) SELECT id,?,'','' FROM docs", indexText("platypus"))
	f.must(err)
	f.must(tx.Commit())

	terms, _ := parseQuery("platypus")
	for _, test := range []struct {
		budget int
		want   []string
	}{
		{1, []string{""}},                   // One refusal, no partially returned metadata.
		{2, []string{"job", "job", "note"}}, // Two selected candidates + a count-only representative.
	} {
		rows, err := f.index.reader.QueryContext(t.Context(),
			strings.ReplaceAll(hitsSQL, "{{words}}", projectWords("project_one")),
			match(terms), "project_one", "job", 0, 1, test.budget, 1)
		f.must(err)
		var kinds []string
		for rows.Next() {
			var h hit
			var total int64
			f.must(rows.Scan(&h.kind, &h.owner, &h.part, &h.place, &total, &h.source, &h.key, &h.revision))
			kinds = append(kinds, h.kind)
		}
		f.must(rows.Err())
		f.must(rows.Close())
		if !slices.Equal(kinds, test.want) {
			t.Errorf("candidate budget %d: got %q, want %q", test.budget, kinds, test.want)
		}
	}
	// Overview rank one includes both job documents and one note. The
	// optional second note fits budget 4, but not budget 3. Neither case
	// skips an owner or loses kind totals.
	for _, budget := range []int{3, 4} {
		rows, err := f.index.reader.QueryContext(t.Context(),
			strings.ReplaceAll(hitsSQL, "{{words}}", projectWords("project_one")),
			match(terms), "project_one", "", 0, 2, budget, 1)
		f.must(err)
		var notes []int64
		var jobs int
		for rows.Next() {
			var h hit
			var total int64
			f.must(rows.Scan(&h.kind, &h.owner, &h.part, &h.place, &total, &h.source, &h.key, &h.revision))
			switch h.kind {
			case "job":
				jobs++
				if total != 1 || h.place != 1 {
					t.Fatal("wrong job rank/count", h, total)
				}
			case "note":
				notes = append(notes, h.place)
				if total != 2 {
					t.Fatal("wrong note count", total)
				}
			default:
				t.Fatal("unexpected budget refusal", h)
			}
		}
		f.must(rows.Err())
		f.must(rows.Close())
		want := []int64{1}
		if budget == 4 {
			want = append(want, 2)
		}
		if jobs != 2 || !slices.Equal(notes, want) {
			t.Fatalf("budget %d: job candidates %d notes %v want %v", budget, jobs, notes, want)
		}
	}

}

// Compare the singleton fast path to the complete grouped ranking on the same
// project corpus, including tie order, offset pages and exact cross-kind counts.
func TestSingletonSearchMatchesGroupedRanking(t *testing.T) {
	f := newFixture(t)
	tx, err := f.index.writer.Begin()
	f.must(err)
	defer tx.Rollback()
	f.must(ensureProjectWords(t.Context(), tx, "project_one"))
	_, err = tx.Exec(`INSERT INTO sources(id,project,source,key,revision,title_hash) VALUES
 (1,'project_one','job','job',1,''),(2,'project_one','progress','progress',1,''),
 (3,'project_one','note','n1',1,''),(4,'project_one','note','n2',1,''),
 (5,'project_one','note','n3',1,''),(6,'project_one','run','run',1,'')`)
	f.must(err)
	_, err = tx.Exec(`INSERT INTO docs(id,source_id,project,kind,owner,part) VALUES
 (1,1,'project_one','job','job',0),(2,2,'project_one','job','job',0),
 (3,3,'project_one','note','n1',0),(4,4,'project_one','note','n2',0),
 (5,5,'project_one','note','n3',0),(6,6,'project_one','finding','run',0),
 (7,6,'project_one','finding','run',1),(8,6,'project_one','finding','run',2)`)
	f.must(err)
	for _, invalid := range []string{
		`INSERT INTO docs(source_id,project,kind,owner,part) VALUES(3,'project_one','note','n1',0)`,
		`INSERT INTO docs(source_id,project,kind,owner,part) VALUES(6,'project_one','finding','run',1)`,
		`INSERT INTO docs(source_id,project,kind,owner,part) VALUES(1,'project_one','job','job',1)`,
	} {
		if _, err = tx.Exec(invalid); err == nil {
			t.Fatal("invalid singleton ownership accepted", invalid)
		}
	}
	_, err = tx.Exec("INSERT INTO " + projectWords("project_one") + "(rowid,title,body,ids) VALUES (1,'common','',''),(2,'common','',''),(3,'common','',''),(4,'common','',''),(5,'','common common',''),(6,'common','',''),(7,'common','',''),(8,'','common common','')")
	f.must(err)
	f.must(tx.Commit())
	type result struct {
		counts   Counts
		hits     []hit
		overflow bool
	}
	query := func(sqlText, kind string, offset, limit, budget int) result {
		args := []any{"common", "project_one", kind, offset, offset + limit, budget}
		if sqlText == hitsSQL {
			args = append(args, offset+limit)
		}
		rows, err := f.index.reader.QueryContext(t.Context(), strings.ReplaceAll(sqlText, "{{words}}", projectWords("project_one")), args...)
		f.must(err)
		defer rows.Close()
		var out result
		for rows.Next() {
			var h hit
			var total int64
			f.must(rows.Scan(&h.kind, &h.owner, &h.part, &h.place, &total, &h.source, &h.key, &h.revision))
			switch h.kind {
			case "":
				out.overflow = true
			case "job":
				out.counts.Job = total
			case "note":
				out.counts.Note = total
			case "finding":
				out.counts.Finding = total
			}
			if h.kind == kind && h.place > int64(offset) && h.place <= int64(offset+limit) {
				out.hits = append(out.hits, h)
			}
		}
		f.must(rows.Err())
		return out
	}
	for _, kind := range []string{"note", "finding"} {
		for _, page := range [][3]int{{0, 3, 3}, {0, 1, 1}, {1, 1, 1}, {2, 5, 1}, {4, 2, 0}, {0, 2, 1}} {
			want := query(hitsSQL, kind, page[0], page[1], page[2])
			got := query(singletonHitsSQL, kind, page[0], page[1], page[2])
			if got.counts != want.counts || got.overflow != want.overflow || !slices.Equal(got.hits, want.hits) {
				t.Fatalf("%s %v: got %+v, want %+v", kind, page, got, want)
			}
		}
	}
}

// Keep the real production deadline under -race independently of the large
// performance witness: both index slots are occupied, not a slow test corpus.
func TestSearchDeadlineRemainsBounded(t *testing.T) {
	f := newFixture(t)
	if queryTimeout != 2*time.Second || f.index.limit != queryTimeout {
		t.Fatalf("production search deadline changed: %s", queryTimeout)
	}
	// Exercise the same common-term ranking and exact cross-kind counts on
	// a bounded real source corpus before testing an exhausted search lane.
	job := f.job("one", "Common job", "Common brief")
	f.write("PATCH", "project_one/jobs/"+job, map[string]any{"expected_revision": 1, "progress": map[string]any{"summary": "Common progress"}})
	f.note("one", "Common note")
	f.write("POST", "project_one/reviews/observations", review(0, "run", "Common finding"))
	f.must(f.index.compare(t.Context()))
	if got := f.search("one", "common", "&kind=finding"); got.Counts != (Counts{Job: 1, Note: 1, Finding: 1}) || len(got.Items) != 1 {
		t.Fatalf("bounded common search: %+v", got)
	}
	for i := 0; i < cap(f.index.slots); i++ {
		f.index.slots <- struct{}{}
	}
	defer func() {
		for i := 0; i < cap(f.index.slots); i++ {
			<-f.index.slots
		}
	}()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	var counts Counts
	hits, err := f.index.find(ctx, "project_one", `"common"`, "finding", 0, 1, &counts)
	var failure *core.Error
	if ctx.Err() != nil || !errors.As(err, &failure) || failure.Status != http.StatusServiceUnavailable || failure.Code != "overloaded" || len(hits) != 0 || counts != (Counts{}) {
		t.Fatalf("search did not refuse within its own deadline: hits=%+v counts=%+v err=%v outer=%v", hits, counts, err, ctx.Err())
	}
}

func TestSearchLookaheadCannotRefuseARequestedOwnerThatFits(t *testing.T) {
	f := newFixture(t)
	// Ten thousand candidates under -race can outlast the production deadline,
	// which TestSearchDeadlineRemainsBounded covers.
	f.index.limit = time.Minute
	job := f.job("one", "platypus platypus platypus", "platypus")
	f.must(f.index.follow(t.Context()))
	tx, err := f.index.writer.Begin()
	f.must(err)
	defer tx.Rollback()
	const series = "WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i+1 FROM n WHERE i<?) "
	_, err = tx.Exec(series+"INSERT INTO sources(project,source,key,revision,title_hash) SELECT 'project_one','progress','synthetic-'||i,0,'' FROM n", maxCandidates+1)
	f.must(err)
	_, err = tx.Exec("INSERT INTO docs(source_id,project,kind,owner,part) SELECT id,project,'job','synthetic-job',0 FROM sources WHERE source='progress'")
	f.must(err)
	_, err = tx.Exec("INSERT INTO "+projectWords("project_one")+"(rowid,title,body,ids) SELECT id,?,'','' FROM docs WHERE owner='synthetic-job'", indexText("platypus "+strings.Repeat("noise ", 20)))
	f.must(err)
	f.must(tx.Commit())
	var counts Counts
	direct, err := f.index.find(t.Context(), "project_one", `"platypus"`, "job", 0, 1, &counts)
	f.must(err)
	if len(direct) != 1 || direct[0].owner != job {
		t.Fatalf("fixture did not rank the small owner first: %+v", direct)
	}
	result := f.search("one", "platypus", "&kind=job&limit=1")
	if len(result.Items) != 1 || result.Items[0].ID != job || !result.HasMore || result.Cursor == "" || result.Counts.Job != 2 {
		t.Fatalf("requested owner did not fit: %+v", result)
	}
	next := f.call("GET", "project_one/search?q=platypus&kind=job&limit=1&cursor="+url.QueryEscape(result.Cursor), readerToken("one"), nil)
	if next.Code != http.StatusBadRequest || !strings.Contains(next.Body.String(), "search_too_broad") {
		t.Fatalf("oversized requested owner must refuse, not skip: %d %s", next.Code, next.Body)
	}
	// With the first owner now stale, the optional oversized rank is
	// still unexamined. Return an empty page with the same rank-one cursor,
	// not an error caused by lookahead or a cursor past the oversized rank.
	_, err = f.store.DB().Exec("UPDATE jobs SET title='changed',brief='changed',revision=revision+1 WHERE project_id=? AND id=?", "project_one", job)
	f.must(err)
	stale := f.search("one", "platypus", "&kind=job&limit=1")
	if len(stale.Items) != 0 || !stale.HasMore || stale.Cursor != result.Cursor || stale.Counts != result.Counts {
		t.Fatalf("trimmed stale page skipped a rank: %+v", stale)
	}
}

func TestSearchReadDamageRebuildsDisposableIndex(t *testing.T) {
	f := newFixture(t)
	job := f.job("one", "platypus", "test damage")
	f.must(f.index.follow(t.Context()))
	// Corrupt the FTS segment leaf, not the authoritative DB or the
	// sidecar identity/source metadata. A MATCH must discover the damage.
	res, err := f.index.writer.Exec("UPDATE " + projectWords("project_one") + "_data SET block=x'ff' WHERE id>10")
	f.must(err)
	n, err := res.RowsAffected()
	f.must(err)
	if n == 0 {
		t.Fatal("no FTS segment leaf")
	}
	var counts Counts
	_, err = f.index.find(t.Context(), "project_one", `"platypus"`, "job", 0, 1, &counts)
	if err == nil {
		t.Fatal("corrupt FTS data was not detected by a read")
	}
	if !f.index.readerDamaged.Load() {
		t.Fatal("owner was not notified of read-discovered damage")
	}
	var built string
	f.must(f.index.writer.QueryRow("SELECT value FROM state WHERE key='built'").Scan(&built))
	if built != "1" {
		t.Fatal("fixture lost side-file metadata")
	}
	// Normal owner tick with no new source events and no comparison due.
	mark, err := f.store.ChangeMark(t.Context())
	f.must(err)
	compared := time.Now()
	f.must(f.index.step(t.Context(), &mark, &compared))
	if f.index.readerDamaged.Load() {
		t.Fatal("retired generation damage signal survived repair")
	}
	got := f.search("one", "platypus", "&kind=job")
	if len(got.Items) != 1 || got.Items[0].ID != job {
		t.Fatalf("owner did not repair index: %+v", got)
	}
}

func TestSearchCanceledReadDoesNotFlagIndexDamage(t *testing.T) {
	f := newFixture(t)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	var counts Counts
	_, err := f.index.find(ctx, "project_one", `"platypus"`, "job", 0, 1, &counts)
	if err == nil || f.index.readerDamaged.Load() {
		t.Fatal("canceled search marked disposable file damaged", err)
	}
	// Ordinary subsequent reads still use this generation.
	if got := f.search("one", "platypus", "&kind=job"); len(got.Items) != 0 {
		t.Fatal(got)
	}
}

func TestSearchStartupReturnsDistinctRetryableRefusal(t *testing.T) {
	f := newFixture(t)
	f.index.close()
	response := f.call("GET", "project_one/search?q=platypus&kind=job", readerToken("one"), nil)
	if response.Code != http.StatusServiceUnavailable || !strings.Contains(response.Body.String(), "search_unavailable") {
		t.Fatalf("expected startup refusal: %d %s", response.Code, response.Body)
	}
}
