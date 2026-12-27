package projectmap

import (
	"context"
	"database/sql"
	"fmt"
	"net/http"
	"strings"

	"github.com/FireController-FireDevOps/FireController/internal/core"
)

// A placed entry is one of the handwritten parts at the top of the Project
// page. Its phases are the steps, or for an area its parts.
const (
	PlacementGoal  = "goal"
	PlacementArea  = "area"
	PlacementPiece = "piece"
)

// placementLimits is how many of each the page shows at once.
var placementLimits = map[string]int{PlacementGoal: 1, PlacementArea: 24, PlacementPiece: 12}

const placementSQL = `json_extract(state_json,'$.placement')`

// validStep keeps the state of a step to the words the page can draw. A goal's
// or piece's step can add a short note after a colon.
func validStep(placement, state string) bool {
	if placement == PlacementArea {
		return state == "not started" || state == "partly built" || state == "proven" || state == "finished"
	}
	word, note, noted := strings.Cut(state, ": ")
	return (word == "done" || word == "now" || word == "next" || word == "later") && (!noted || named(note, 160))
}

func invalidStep(placement string) error {
	if placement == PlacementArea {
		return core.Fail("validation_failed", "Use not started, partly built, proven or finished as the state of each part of an area.", 400)
	}
	return core.Fail("validation_failed", "Start the state of each step with done, now, next or later, with an optional note after a colon and a space.", 400)
}

// admitPlacement keeps the page to one goal and a readable number of cards.
func admitPlacement(ctx context.Context, tx *sql.Tx, e Entry) error {
	if e.Placement == "" || e.Archived {
		return nil
	}
	var others int
	if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM project_map_entries WHERE project_id=? AND archived=0 AND id<>? AND `+placementSQL+`=?`, e.ProjectID, e.ID, e.Placement).Scan(&others); err != nil {
		return err
	}
	if limit := placementLimits[e.Placement]; others >= limit {
		message := fmt.Sprintf("The Project page shows at most %d entries placed as %s. Archive one or clear its placement first.", limit, e.Placement)
		if limit == 1 {
			message = "The Project page already has a " + e.Placement + ". Update that entry, or archive it first."
		}
		return core.Fail("validation_failed", message, 400)
	}
	return nil
}

// Overview is everything the top of the Project page shows.
type Overview struct {
	ProjectID string  `json:"project_id"`
	Goal      *Entry  `json:"goal,omitempty"`
	Areas     []Entry `json:"areas"`
	Pieces    []Entry `json:"pieces"`
	// UpdatedAt is the last change to any handwritten part.
	UpdatedAt  string `json:"updated_at,omitempty"`
	ActiveJobs int    `json:"active_jobs"`
	// Pulls is missing until GitHub has been asked. Read again for it.
	Pulls *Pulls `json:"pulls,omitempty"`
}

// Pulls counts a repository's pull requests.
type Pulls struct {
	Open         int    `json:"open"`
	Merged       int    `json:"merged"`
	MergedMonth  int    `json:"merged_30_days"`
	FirstMergeAt string `json:"first_merge_at,omitempty"`
	// Weeks are the latest weeks, oldest first, the last one still running.
	Weeks     []PullWeek `json:"weeks"`
	CountedAt string     `json:"counted_at"`
}
type PullWeek struct {
	// Monday is the day the week starts, in UTC.
	Monday string `json:"monday"`
	Merged int    `json:"merged"`
}

// PullCounts returns what is known now and never waits for GitHub.
type PullCounts func(repository string, id int64) *Pulls

// readPlaced returns the page's handwritten entries in their shown order.
func readPlaced(ctx context.Context, tx *sql.Tx, project string) ([]Entry, error) {
	rows, err := tx.QueryContext(ctx, `SELECT id,kind,title,state,archived,revision,CASE WHEN length(CAST(state_json AS BLOB))<=? THEN state_json ELSE NULL END
 FROM project_map_entries WHERE project_id=? AND archived=0 AND `+placementSQL+` IS NOT NULL ORDER BY `+editorialPositionSQL+`,id LIMIT 64`, maxEntryBytes, project)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var entries []Entry
	for rows.Next() {
		var summary Summary
		var raw sql.NullString
		if err := rows.Scan(&summary.ID, &summary.Kind, &summary.Title, &summary.State, &summary.Archived, &summary.Revision, &raw); err != nil {
			return nil, err
		}
		e, err := checkEntryRow(project, summary.ID, summary, raw)
		if err != nil {
			return nil, err
		}
		entries = append(entries, e)
	}
	return entries, rows.Err()
}

func readOverview(store *core.Store, pulls PullCounts) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		scope, ok := scopeFor(store, w, r)
		if !ok {
			return
		}
		out := Overview{ProjectID: scope.ProjectID, Areas: []Entry{}, Pieces: []Entry{}}
		var repository string
		var repositoryID int64
		err := store.Read(r.Context(), scope, func(ctx context.Context, tx *sql.Tx) error {
			entries, err := readPlaced(ctx, tx, scope.ProjectID)
			if err != nil {
				return err
			}
			for _, e := range entries {
				switch e.Placement {
				case PlacementGoal:
					out.Goal = &e
				case PlacementArea:
					out.Areas = append(out.Areas, e)
				case PlacementPiece:
					out.Pieces = append(out.Pieces, e)
				}
				out.UpdatedAt = max(out.UpdatedAt, e.UpdatedAt)
			}
			return tx.QueryRowContext(ctx, `SELECT repository,github_repository_id,(SELECT count(*) FROM jobs j WHERE j.project_id=p.id AND j.status='active') FROM projects p WHERE id=?`, scope.ProjectID).Scan(&repository, &repositoryID, &out.ActiveJobs)
		})
		if err == nil && pulls != nil {
			out.Pulls = pulls(repository, repositoryID)
		}
		if err != nil {
			core.WriteError(w, err)
			return
		}
		core.WriteViewJSON(w, r, out)
	}
}
