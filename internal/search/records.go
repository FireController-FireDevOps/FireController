package search

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/FireController-FireDevOps/FireController/internal/reviewprovider"
)

// The words of a job are its title and brief plus every retained progress
// entry, each its own document so an old entry can be found and shown. Notes
// count whoever they are addressed to, as every project reader can list them.
// Inbox messages, credentials, settings and raw review captures are left out.

const findingRow = `SELECT f.position,f.source_finding_id,t.title,t.detail,coalesce(nullif(f.corrected_severity,''),t.severity),f.disposition,f.decision_reason,f.proof_note,f.fix_sha,v.pull_number,v.channel,v.head_sha,CASE WHEN v.finished_at<>'' THEN v.finished_at ELSE v.started_at END,m.version_revision
FROM review_current_runs c
JOIN review_run_memberships m ON m.project_id=c.project_id AND m.id=c.id AND m.start_revision=c.start_revision
JOIN review_run_versions v ON v.project_id=m.project_id AND v.id=m.id AND v.version_revision=m.version_revision
JOIN review_finding_versions f ON f.project_id=m.project_id AND f.run_id=m.id AND f.run_version_revision=m.version_revision
JOIN review_finding_texts t ON t.project_id=f.project_id AND t.run_id=f.run_id AND t.source_finding_id=f.source_finding_id AND t.text_revision=f.text_revision
WHERE c.project_id=? AND c.id=?`

type finding struct {
	position                                                                int64
	sourceFindingID                                                         string
	title, detail, severity, disposition, reason, proof, fix, channel, head string
	pull                                                                    int64
	at                                                                      string
	revision                                                                int64
}

func (f *finding) fields() []any {
	return []any{&f.position, &f.sourceFindingID, &f.title, &f.detail, &f.severity, &f.disposition, &f.reason, &f.proof, &f.fix, &f.pull, &f.channel, &f.head, &f.at, &f.revision}
}

// Revalidate only changed indexed documents and progress whose indexed job title
// can change without changing the immutable progress revision. Use the same
// prepared word stream and SQLite tokenizer as the index, including its fold
// and phrase/column boundaries, rather than mistaking snippet selection for
// query satisfaction.
// The request-private database stays in memory and never touches owner storage.
type currentMatcher struct {
	db         *sql.DB
	expression string
}

func (m *currentMatcher) close() {
	if m.db != nil {
		_ = m.db.Close()
	}
}

func (m *currentMatcher) matches(ctx context.Context, d doc) (bool, error) {
	if m.db == nil {
		db, err := sql.Open("sqlite", ":memory:")
		if err != nil {
			return false, err
		}
		m.db = db
		db.SetMaxOpenConns(1)
		db.SetMaxIdleConns(1)
		if _, err = db.ExecContext(ctx, "PRAGMA temp_store=MEMORY"); err != nil {
			return false, err
		}
		if _, err = db.ExecContext(ctx, `CREATE VIRTUAL TABLE current_words USING fts5(title,body,ids,content='',contentless_delete=1,`+ftsTokenizer+`)`); err != nil {
			return false, err
		}
	}
	if _, err := m.db.ExecContext(ctx, `INSERT INTO current_words(rowid,title,body,ids) VALUES(1,?,?,?)`, indexText(d.title), indexText(d.body), indexText(d.ids)); err != nil {
		return false, err
	}
	var found bool
	if err := m.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM current_words WHERE current_words MATCH ?)`, m.expression).Scan(&found); err != nil {
		return false, err
	}
	if _, err := m.db.ExecContext(ctx, `DELETE FROM current_words WHERE rowid=1`); err != nil {
		return false, err
	}
	return found, nil
}

func jobDocument(id, title, brief, worker string) doc {
	return doc{owner: id, title: title, body: brief, ids: id + " " + worker}
}

func noteDocument(id, body, job, worker, phase string) (doc, bool) {
	title, rest, shortened := noteTitle(body)
	return doc{owner: id, title: title, body: rest, ids: joinText(id, job, worker, phase)}, shortened
}

func (f finding) document(run string) doc {
	return doc{owner: run, part: f.position, title: f.title, body: joinText(f.detail, f.reason, f.proof),
		ids: joinText(run, "PR "+strconv.FormatInt(f.pull, 10), f.channel, f.severity, f.disposition, f.head, f.fix)}
}

func load(ctx context.Context, tx *sql.Tx, r ref) (version sourceVersion, docs []doc, err error) {
	switch r.source {
	case sourceJob:
		var title, brief, worker string
		err = tx.QueryRowContext(ctx, `SELECT revision,title,brief,coalesce(worker_id,'') FROM jobs WHERE project_id=? AND id=?`, r.project, r.key).Scan(&version.revision, &title, &brief, &worker)
		return version, []doc{jobDocument(r.key, title, brief, worker)}, err
	case sourceProgress:
		var job, title, summary, next, blocker, evidence string
		err = tx.QueryRowContext(ctx, `SELECT p.job_id,j.title,p.summary,p.next,p.blocker,p.evidence_json FROM job_progress_history p JOIN jobs j ON j.project_id=p.project_id AND j.id=p.job_id WHERE p.sequence=CAST(? AS INTEGER) AND p.project_id=?`, r.key, r.project).Scan(&job, &title, &summary, &next, &blocker, &evidence)
		text := joinText(summary, next, blocker, evidenceText(evidence))
		if err != nil || text == "" {
			return progressVersion(title), nil, err
		}
		// The title is repeated so a search can combine it with progress text.
		return progressVersion(title), []doc{{owner: job, title: title, body: text}}, nil
	case sourceNote:
		var body, job, worker, phase string
		err = tx.QueryRowContext(ctx, `SELECT revision,body,coalesce(job_id,''),coalesce(worker_id,''),phase FROM notes WHERE project_id=? AND id=?`, r.project, r.key).Scan(&version.revision, &body, &job, &worker, &phase)
		document, _ := noteDocument(r.key, body, job, worker, phase)
		return version, []doc{document}, err
	case sourceRun:
		// A run with no findings is recorded too, so it is not read again.
		err = tx.QueryRowContext(ctx, `SELECT m.version_revision FROM review_current_runs c JOIN review_run_memberships m ON m.project_id=c.project_id AND m.id=c.id AND m.start_revision=c.start_revision WHERE c.project_id=? AND c.id=?`, r.project, r.key).Scan(&version.revision)
		if err != nil {
			return sourceVersion{}, nil, err
		}
		rows, err := tx.QueryContext(ctx, findingRow, r.project, r.key)
		if err != nil {
			return sourceVersion{}, nil, err
		}
		defer rows.Close()
		for rows.Next() {
			var f finding
			if err = rows.Scan(f.fields()...); err != nil {
				return sourceVersion{}, nil, err
			}
			docs = append(docs, f.document(r.key))
		}
		return version, docs, rows.Err()
	}
	return sourceVersion{}, nil, fmt.Errorf("unknown search source %q", r.source)
}

func evidenceText(stored string) string {
	var entries []string
	if json.Unmarshal([]byte(stored), &entries) != nil {
		return stored
	}
	return strings.Join(entries, "\n")
}

func joinText(parts ...string) string {
	kept := parts[:0:0]
	for _, part := range parts {
		if part != "" {
			kept = append(kept, part)
		}
	}
	return strings.Join(kept, "\n")
}

// noteTitle uses a note's first line as its title, since notes have none.
func noteTitle(body string) (title, rest string, shortened bool) {
	title, rest, _ = strings.Cut(strings.TrimSpace(body), "\n")
	title = strings.TrimSpace(strings.TrimLeft(title, "# "))
	if short := cutText(title, 160); short != title {
		return title, body, true
	}
	return title, strings.TrimSpace(rest), false
}

func cutText(text string, runes int) string {
	count := 0
	for i := range text {
		if count == runes {
			return strings.TrimSpace(text[:i]) + "…"
		}
		count++
	}
	return text
}

// Item is one job, note or finding that matches. Field says which part of the
// record the snippet comes from; an earlier_progress match has its own time.
type Item struct {
	Kind            string `json:"kind"`
	ID              string `json:"id"`
	Finding         *int64 `json:"finding,omitempty"`
	SourceFindingID string `json:"source_finding_id,omitempty"`
	Title           string `json:"title"`
	Snippet         string `json:"snippet"`
	Field           string `json:"field"`
	Status          string `json:"status"`
	Severity        string `json:"severity,omitempty"`
	PullNumber      int64  `json:"pull_number,omitempty"`
	Channel         string `json:"channel,omitempty"`
	JobID           string `json:"job_id,omitempty"`
	WorkerID        string `json:"worker_id,omitempty"`
	At              string `json:"at"`
}

type part struct{ name, text, at string }

// read returns the hit as it is stored now. It is skipped when the record is
// gone, or has changed and no longer holds the words.
func (h hit) read(ctx context.Context, tx *sql.Tx, project string, terms []term, matcher *currentMatcher) (Item, bool, error) {
	item := Item{Kind: h.kind, ID: h.owner}
	var parts []part
	var currentDoc doc
	var shortenedTitle bool
	var err error
	revision := h.revision
	switch h.kind {
	case "job":
		var brief string
		var current int64
		// Progress is updated with the last appended sequence. Imported
		// checkpoints may share one job revision, so revision is not identity.
		err = tx.QueryRowContext(ctx, `SELECT j.title,j.brief,j.status,coalesce(j.worker_id,''),j.revision,j.updated_at,
 coalesce((SELECT sequence FROM job_progress_history WHERE project_id=p.project_id AND job_id=p.job_id ORDER BY sequence DESC LIMIT 1),0)
 FROM jobs j LEFT JOIN job_progress p ON p.project_id=j.project_id AND p.job_id=j.id WHERE j.project_id=? AND j.id=?`, project, h.owner).
			Scan(&item.Title, &brief, &item.Status, &item.WorkerID, &revision, &item.At, &current)
		if err != nil {
			break
		}
		currentDoc = jobDocument(h.owner, item.Title, brief, item.WorkerID)
		if h.source == sourceProgress {
			var summary, next, blocker, evidence, at string
			var entry int64
			err = tx.QueryRowContext(ctx, `SELECT summary,next,blocker,evidence_json,created_at,sequence FROM job_progress_history WHERE sequence=CAST(? AS INTEGER) AND project_id=? AND job_id=?`, h.key, project, h.owner).Scan(&summary, &next, &blocker, &evidence, &at, &entry)
			currentDoc = doc{owner: h.owner, title: item.Title, body: joinText(summary, next, blocker, evidenceText(evidence))}
			if entry == current {
				at = ""
				parts = append(parts, part{"progress", summary, at}, part{"next", next, at}, part{"blocker", blocker, at}, part{"evidence", evidenceText(evidence), at})
			} else {
				parts = append(parts, part{"earlier_progress", joinText(summary, next, blocker, evidenceText(evidence)), at})
			}
		}
		parts = append(parts, part{"brief", brief, ""})
	case "note":
		var body, phase string
		err = tx.QueryRowContext(ctx, `SELECT body,status,coalesce(job_id,''),coalesce(worker_id,''),phase,revision,updated_at FROM notes WHERE project_id=? AND id=?`, project, h.owner).
			Scan(&body, &item.Status, &item.JobID, &item.WorkerID, &phase, &revision, &item.At)
		currentDoc, shortenedTitle = noteDocument(h.owner, body, item.JobID, item.WorkerID, phase)
		item.Title = cutText(currentDoc.title, 160)
		parts = append(parts, part{"note", currentDoc.body, ""})
	case "finding":
		var f finding
		err = tx.QueryRowContext(ctx, findingRow+` AND f.position=?`, project, h.owner, h.part).Scan(f.fields()...)
		revision = f.revision
		currentDoc = f.document(h.owner)
		item.Finding, item.Title, item.Status, item.Severity = &f.position, f.title, f.disposition, reviewprovider.ShownSeverity(f.severity)
		item.SourceFindingID = f.sourceFindingID
		item.PullNumber, item.Channel, item.At = f.pull, f.channel, f.at
		parts = append(parts, part{"finding", f.detail, ""}, part{"decision", f.reason, ""}, part{"fix", f.proof, ""})
	}
	if errors.Is(err, sql.ErrNoRows) {
		return item, false, nil
	}
	if err != nil {
		return item, false, err
	}
	if revision != h.revision || h.source == sourceProgress {
		found, err := matcher.matches(ctx, currentDoc)
		if err != nil || !found {
			return item, false, err
		}
	}
	best, most := parts[0], 0
	snippetTitle := item.Title
	// Only the synthetic ellipsis on a shortened note title can be removed
	// when matching its duplicate prefix in the full retained note body.
	if shortenedTitle {
		snippetTitle = strings.TrimSuffix(snippetTitle, "…")
	}
	for _, p := range parts {
		snippet, matched := snippetFor(plainText(p.text, snippetTitle), terms)
		if matched > most || item.Snippet == "" && most == 0 {
			best, most, item.Snippet = p, matched, snippet
		}
	}
	item.Field, item.Title = best.name, cutText(item.Title, 200)
	if best.at != "" {
		item.At = best.at
	}
	return item, true, nil
}
