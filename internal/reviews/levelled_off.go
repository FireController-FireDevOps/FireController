package reviews

import (
	"context"
	"database/sql"
	"time"
)

// The rule and its numbers are the user's (23 Dec 2026); the behaviour register
// records them. It is advice only: nothing schedules or stops a round from it.
const (
	levelledOffRounds   = 3
	levelledOffMaxScore = 5
	levelledOffMaxLines = 1000
	minorPoints         = 2
	trivialPoints       = 1
	// A page never waits long for GitHub. Without the answer the line is left out.
	levelledOffLinesBudget = 3 * time.Second
)

// LevelledOff says a PR's last few Hosted and CLI rounds found little.
type LevelledOff struct {
	Rounds       int     `json:"rounds"`
	AverageScore float64 `json:"average_score"`
}

// ChangedLinesReader counts the lines changed between two exact commits.
type ChangedLinesReader func(ctx context.Context, project, from, to string) (int64, error)

// readLevelledOff applies every part of the rule that FireController has
// stored. It returns the reviewed commits, oldest first, for the size check.
func readLevelledOff(ctx context.Context, tx *sql.Tx, project, snapshot string, number int64) (*LevelledOff, []string, error) {
	rows, err := tx.QueryContext(ctx, `WITH selected AS (SELECT id,source,source_run_id,channel,head_sha,complete,finalized,found,coverage_limits_json,run_order,coalesce(nullif(finished_at,''),started_at) AS raw_time
 FROM review_runs WHERE project_id=? AND snapshot_id=? AND pull_number=? AND channel IN ('hosted','cli') AND outcome='completed'),
 normalized AS (SELECT *,`+normalizedTimelineTimeSQL+` AS timeline_time FROM selected),
 ordered AS (SELECT *,`+timelineKeySQL+` AS timeline_key FROM normalized)
 SELECT id,source,source_run_id,channel,head_sha,complete,finalized,found,coverage_limits_json FROM ordered ORDER BY timeline_key DESC,run_order DESC,id DESC LIMIT ?`,
		project, snapshot, number, levelledOffRounds)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	runs := []RunSummary{}
	for rows.Next() {
		var run RunSummary
		var limits string
		if err := rows.Scan(&run.ID, &run.Source, &run.SourceRunID, &run.Channel, &run.HeadSHA, &run.Complete, &run.Finalized, &run.Found, &limits); err != nil {
			return nil, nil, err
		}
		if err := strictStoredJSON(limits, &run.CoverageLimits); err != nil {
			return nil, nil, err
		}
		runs = append(runs, run)
	}
	if err := rows.Err(); err != nil {
		return nil, nil, err
	}
	rows.Close()
	if len(runs) < levelledOffRounds {
		return nil, nil, nil
	}
	if err := attachMissingFindings(ctx, tx, project, runs); err != nil {
		return nil, nil, err
	}
	var score int64
	heads := make([]string, len(runs))
	for i, run := range runs {
		if !run.Complete || !run.Finalized || run.MissingFindings || run.HeadSHA == "" {
			return nil, nil, nil
		}
		points, quiet, err := quietRoundScore(ctx, tx, project, snapshot, number, run)
		if err != nil || !quiet {
			return nil, nil, err
		}
		score += points
		heads[len(runs)-1-i] = run.HeadSHA
	}
	if score > levelledOffMaxScore*levelledOffRounds {
		return nil, nil, nil
	}
	return &LevelledOff{Rounds: levelledOffRounds, AverageScore: float64(score) / levelledOffRounds}, heads, nil
}

// quietRoundScore scores one round's accepted findings by their current
// decisions. A round with a major, an undecided finding or one whose severity
// or text is missing is not quiet. A deferred major counts as a major. Routed
// findings don't count, as another PR fixes them.
func quietRoundScore(ctx context.Context, tx *sql.Tx, project, snapshot string, number int64, run RunSummary) (int64, bool, error) {
	rows, err := tx.QueryContext(ctx, `SELECT t.severity,f.disposition,CASE WHEN t.severity IN ('','unknown') THEN substr(CAST(t.detail AS BLOB),1,4096) ELSE x'' END FROM review_runs r
 JOIN review_finding_versions f ON f.project_id=r.project_id AND f.run_id=r.id
 AND f.pull_number=r.pull_number AND f.run_version_revision=r.version_revision`+historyFindingTextJoin+`
 WHERE r.project_id=? AND r.snapshot_id=? AND r.pull_number=? AND r.id=?`, project, snapshot, number, run.ID)
	if err != nil {
		return 0, false, err
	}
	defer rows.Close()
	var total, score int64
	quiet := true
	for rows.Next() {
		var severity, disposition string
		var detail []byte
		if err := rows.Scan(&severity, &disposition, &detail); err != nil {
			return 0, false, err
		}
		total++
		if disposition == "rejected" || disposition == "routed" {
			continue
		}
		bucket := displayBucket(severity)
		if bucket == "unknown" && run.Channel == "hosted" {
			bucket = displayBucket(derivedHostedSeverity(string(detail)))
		}
		if disposition != "accepted" && disposition != "deferred" || bucket == "major" || bucket == "unknown" {
			quiet = false
			continue
		}
		if disposition != "accepted" {
			continue
		}
		if bucket == "minor" {
			score += minorPoints
		} else {
			score += trivialPoints
		}
	}
	return score, quiet && total == run.Found, rows.Err()
}

// confirmLevelledOff leaves the line out when a big change came between the
// rounds, or when GitHub can't say how big the change was.
func confirmLevelledOff(ctx context.Context, project string, value *LevelledOff, heads []string, lines ChangedLinesReader) *LevelledOff {
	if value == nil {
		return nil
	}
	// Closing the page must not waste the one request GitHub gets.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), levelledOffLinesBudget)
	defer cancel()
	for i := 1; i < len(heads); i++ {
		if heads[i-1] == heads[i] {
			continue
		}
		if lines == nil {
			return nil
		}
		if changed, err := lines(ctx, project, heads[i-1], heads[i]); err != nil || changed >= levelledOffMaxLines {
			return nil
		}
	}
	return value
}
