package reviewexec

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"time"
	"unicode/utf8"

	"github.com/FireController-FireDevOps/FireController/internal/core"
	"github.com/FireController-FireDevOps/FireController/internal/reviews"
)

// A few saved records cannot be worked around: without them nobody can tell
// whether a review still runs, how many are left, or what a person chose. Such
// a hold has an action that the project's coordinator or a manager can take
// from the website or the tools, so it never needs a FireController developer.
const (
	recordRunning  = "running_review"
	recordRounds   = "rounds"
	recordPause    = "pause"
	recordSettings = "settings"
	recordResult   = "result"

	fixTreatAsEnded  = "treat_as_ended"
	fixSetRounds     = "set_reviews_left"
	fixKeepPaused    = "keep_paused"
	fixResume        = "resume"
	fixSaveSettings  = "save_settings"
	fixEndedByItself = "ended_by_itself"
	fixCounted       = "counted_from_history"
	fixReturned      = "returned_to_queue"
)

// RecordHold is one hold that a saved record nobody can read causes.
type RecordHold struct {
	ProjectID   string `json:"project_id"`
	PullNumber  int64  `json:"pull_number"` // 0 is the whole project
	Record      string `json:"record"`
	Channel     string `json:"channel,omitempty"`
	OperationID string `json:"operation_id,omitempty"`
	// Revision is what a normal save over this record must expect.
	Revision int64 `json:"revision,omitempty"`
	Used     int64 `json:"used,omitempty"`
	// Problem and Actions are written for people.
	Problem string            `json:"problem"`
	Actions []RecordFixOption `json:"actions"`
	// SettlesByItself is true while FireController is still expected to put it
	// right, so nobody has been asked yet.
	SettlesByItself bool `json:"settles_by_itself,omitempty"`
	// Token names the damaged rows as they are now. An action repeats it and
	// is refused once any of them has changed.
	Token string `json:"token"`

	kept string
	lost lostSettings
	left *roundsLeft
	// settles says that the next sweep ends the hold.
	settles bool
}

// keptValueLimit bounds one kept value; longer ones keep their start and hash.
const keptValueLimit = 64 << 10

// keptRows copies damaged rows exactly as they are stored.
type keptRows map[string][]map[string]any

func (k keptRows) add(ctx context.Context, q EvidenceQuery, table, where string, args ...any) error {
	rows, err := q.QueryContext(ctx, `SELECT * FROM `+table+` WHERE `+where+` LIMIT 64`, args...)
	if err != nil {
		return err
	}
	defer rows.Close()
	columns, err := rows.Columns()
	if err != nil {
		return err
	}
	for rows.Next() {
		values, pointers := make([]any, len(columns)), make([]any, len(columns))
		for i := range values {
			pointers[i] = &values[i]
		}
		if err := rows.Scan(pointers...); err != nil {
			return err
		}
		row := make(map[string]any, len(columns))
		for i, column := range columns {
			row[column] = keptValue(values[i])
		}
		k[table] = append(k[table], row)
	}
	return rows.Err()
}

func keptValue(value any) any {
	var text string
	switch v := value.(type) {
	case string:
		text = v
	case []byte:
		text = "hex:" + hex.EncodeToString(v)
	case float64:
		return fmt.Sprint(v) // JSON has no infinity.
	case time.Time:
		return v.UTC().Format(time.RFC3339Nano)
	default:
		return v
	}
	if !utf8.ValidString(text) {
		text = "hex:" + hex.EncodeToString([]byte(text))
	}
	if len(text) > keptValueLimit {
		sum := sha256.Sum256([]byte(text))
		end := keptValueLimit
		for !utf8.RuneStart(text[end]) {
			end--
		}
		text = text[:end] + fmt.Sprintf("… (%d bytes, sha256 %x)", len(text), sum)
	}
	return text
}

func (h *RecordHold) seal(k keptRows) error {
	body, err := json.Marshal(k)
	if err != nil {
		return err
	}
	h.kept = string(body)
	sum := sha256.Sum256(append([]byte(h.key()+"\x00"), body...))
	h.Token = hex.EncodeToString(sum[:])
	h.describe()
	return nil
}

// damagedRecord separates a row that cannot be read from failed storage. Only
// the second return ends the caller.
func damagedRecord(ctx context.Context, err error) (bool, error) {
	if err == nil {
		return false, nil
	}
	if ctx.Err() == nil && storedRecordRefused(err) {
		return true, nil
	}
	return false, err
}

// recordHolds lists the holds of one PR, or of a whole project when pull is 0.
func (e *Engine) recordHolds(ctx context.Context, tx *sql.Tx, project string, pull int64) ([]RecordHold, error) {
	return e.collectRecordHolds(ctx, tx, project, pull, false)
}

func (e *Engine) collectRecordHolds(ctx context.Context, tx *sql.Tx, project string, pull int64, batch bool) ([]RecordHold, error) {
	holds, queue, err := e.settingsHolds(ctx, tx, project)
	if err != nil {
		return nil, err
	}
	if pull != 0 {
		queue = []int64{pull}
	}
	var candidates map[int64]holdCandidates
	if batch && len(queue) > 1 {
		candidates, err = listHoldCandidates(ctx, tx, project, queue)
		if err != nil {
			return nil, err
		}
	}
	for _, number := range queue {
		c, checked := candidates[number]
		if !checked || c.pause {
			hold, err := pauseHold(ctx, tx, project, number)
			if err != nil {
				return nil, err
			}
			if hold != nil {
				holds = append(holds, *hold)
			}
		}
		for i, channel := range holdChannels {
			var hold *RecordHold
			if !checked || c.rounds[i] {
				hold, err = roundsHold(ctx, tx, project, number, channel)
				if err != nil {
					return nil, err
				}
			}
			if hold == nil && (!checked || c.result[i]) {
				hold, err = resultHold(ctx, tx, project, number, channel)
				if err != nil {
					return nil, err
				}
			}
			if hold != nil {
				holds = append(holds, *hold)
			}
		}
		if checked && !c.findings {
			continue
		}
		found, err := readSentFindings(ctx, tx, project, number)
		if err != nil {
			return nil, err
		}
		if found.hold == nil {
			continue
		}
		checked, err := findingsChecked(ctx, tx, *found.hold)
		if err != nil {
			return nil, err
		}
		if !checked {
			holds = append(holds, *found.hold)
		}
	}
	running, err := e.runningHolds(ctx, tx, project, pull)
	return append(holds, running...), err
}

// projectQueue is the project's queue, or the open PRs last seen when the
// settings that hold it cannot be read.
func projectQueue(ctx context.Context, tx *sql.Tx, project string) ([]int64, error) {
	rows, err := tx.QueryContext(ctx, `SELECT c.number FROM review_current_pulls c
 JOIN review_pull_memberships m ON m.project_id=c.project_id AND m.number=c.number AND m.start_revision=c.start_revision
 JOIN review_pull_versions v ON v.project_id=m.project_id AND v.number=m.number AND v.version_revision=m.version_revision
 WHERE c.project_id=? AND v.state='open' ORDER BY c.number LIMIT 1000`, project)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var queue []int64
	for rows.Next() {
		var number int64
		if err := rows.Scan(&number); err != nil {
			return nil, err
		}
		queue = append(queue, number)
	}
	return queue, rows.Err()
}

func pauseHold(ctx context.Context, tx *sql.Tx, project string, pull int64) (*RecordHold, error) {
	_, err := readPullScheduling(ctx, tx, project, pull)
	if damaged, err := damagedRecord(ctx, err); err != nil || !damaged {
		return nil, err
	}
	hold := RecordHold{ProjectID: project, PullNumber: pull, Record: recordPause}
	kept := keptRows{}
	if err := kept.add(ctx, tx, "review_pull_scheduling", `project_id=? AND pull_number=?`, project, pull); err != nil {
		return nil, err
	}
	if hold.Revision, err = lostPauseRevision(ctx, tx, project, pull); err != nil {
		return nil, err
	}
	if err := hold.seal(kept); err != nil {
		return nil, err
	}
	return &hold, nil
}

// lostPauseRevision is the highest revision that the damaged row or its
// history still shows, so the next save is newer than both.
func lostPauseRevision(ctx context.Context, tx *sql.Tx, project string, pull int64) (revision int64, err error) {
	err = tx.QueryRowContext(ctx, `SELECT max(1,
 COALESCE((SELECT CASE WHEN typeof(revision)='integer' THEN revision END FROM review_pull_scheduling WHERE project_id=?1 AND pull_number=?2),0),
 COALESCE((SELECT max(revision) FROM events WHERE project_id=?1 AND event_type='review.pull_scheduling_updated' AND resource_id=CAST(?2 AS TEXT) AND typeof(revision)='integer'),0))`, project, pull).Scan(&revision)
	return revision, err
}

// settingsHolds also returns the project's queue.
func (e *Engine) settingsHolds(ctx context.Context, tx *sql.Tx, project string) ([]RecordHold, []int64, error) {
	configuration, _, configurationErr := readConfiguration(ctx, tx, project)
	var refusal *core.Error
	if errors.As(configurationErr, &refusal) && refusal.Code == "reviews_unconfigured" {
		return nil, nil, nil
	}
	configurationLost, err := damagedRecord(ctx, configurationErr)
	if err != nil {
		return nil, nil, err
	}
	schedule, scheduleErr := readScheduling(ctx, tx, project)
	if scheduleErr == nil {
		_, _, scheduleErr = schedulingBasisRevisions(ctx, tx, schedule)
	}
	scheduleLost, err := damagedRecord(ctx, scheduleErr)
	if err != nil {
		return nil, nil, err
	}
	policy, policyErr := readPolicy(ctx, tx, project)
	if errors.As(policyErr, &refusal) && refusal.Code == "reviews_policy_unconfigured" {
		policyErr = nil
	} else if policyErr == nil {
		_, policyErr = readRevisionTiers(ctx, tx, policy)
	}
	policyLost, err := damagedRecord(ctx, policyErr)
	if err != nil {
		return nil, nil, err
	}
	queue := configuration.Queue
	if configurationLost {
		if queue, err = projectQueue(ctx, tx, project); err != nil {
			return nil, nil, err
		}
	}
	if !configurationLost && !scheduleLost && !policyLost {
		return nil, queue, nil
	}
	hold := RecordHold{ProjectID: project, Record: recordSettings}
	kept := keptRows{}
	if configurationLost {
		if err := kept.add(ctx, tx, "review_execution_config", `project_id=?1 AND revision=(SELECT max(revision) FROM review_execution_config WHERE project_id=?1)`, project); err != nil {
			return nil, nil, err
		}
	}
	if scheduleLost {
		if hold.Revision, err = lostSchedulingRevision(ctx, tx, project); err != nil {
			return nil, nil, err
		}
		if err := kept.add(ctx, tx, "review_scheduling", `project_id=?`, project); err != nil {
			return nil, nil, err
		}
		if err := kept.add(ctx, tx, "events", `project_id=?1 AND event_type='review.scheduling_updated' AND resource_id=?1 AND revision=(SELECT revision FROM review_scheduling WHERE project_id=?1)`, project); err != nil {
			return nil, nil, err
		}
	}
	if policyLost {
		if err := kept.add(ctx, tx, "review_policy_config", `project_id=?1 AND revision=(SELECT max(revision) FROM review_policy_config WHERE project_id=?1)`, project); err != nil {
			return nil, nil, err
		}
		if err := kept.add(ctx, tx, "metadata", `key=?`, policyTiersMetadataPrefix+project); err != nil {
			return nil, nil, err
		}
	}
	hold.lost = lostSettings{configuration: configurationLost, schedule: scheduleLost, policy: policyLost}
	if err := hold.seal(kept); err != nil {
		return nil, nil, err
	}
	return []RecordHold{hold}, queue, nil
}

type lostSettings struct{ configuration, schedule, policy bool }

func lostSchedulingRevision(ctx context.Context, tx *sql.Tx, project string) (revision int64, err error) {
	err = tx.QueryRowContext(ctx, `SELECT max(1,
 COALESCE((SELECT CASE WHEN typeof(revision)='integer' THEN revision END FROM review_scheduling WHERE project_id=?1),0),
 COALESCE((SELECT max(revision) FROM events WHERE project_id=?1 AND event_type='review.scheduling_updated' AND resource_id=?1 AND typeof(revision)='integer'),0))`, project).Scan(&revision)
	return revision, err
}

// lastReadableConfiguration finds the newest configuration that can be read
// among the recent ones, and the newest revision number.
func (e *Engine) lastReadableConfiguration(ctx context.Context, tx *sql.Tx, project string) (Configuration, int64, bool, error) {
	var latest int64
	if err := tx.QueryRowContext(ctx, `SELECT COALESCE(max(revision),0) FROM review_execution_config WHERE project_id=?`, project).Scan(&latest); err != nil {
		return Configuration{}, 0, false, err
	}
	rows, err := tx.QueryContext(ctx, `SELECT body_json FROM review_execution_config WHERE project_id=? AND typeof(body_json)='text' ORDER BY revision DESC LIMIT 50`, project)
	if err != nil {
		return Configuration{}, 0, false, err
	}
	var bodies []string
	for rows.Next() {
		var body string
		if err := rows.Scan(&body); err != nil {
			rows.Close()
			return Configuration{}, 0, false, err
		}
		bodies = append(bodies, body)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return Configuration{}, 0, false, err
	}
	for _, body := range bodies {
		body, err := reviews.ResolveQueueConfiguration(ctx, tx, project, body)
		if damaged, err := damagedRecord(ctx, err); err != nil {
			return Configuration{}, 0, false, err
		} else if damaged {
			continue
		}
		var c Configuration
		if json.Unmarshal([]byte(body), &c) == nil && e.validateConfiguration(c) == nil {
			return c, latest, true, nil
		}
	}
	return Configuration{}, latest, false, nil
}

// recordFix is one row of review_record_fixes: who did what about a damaged
// record, why, and the record as it was.
type recordFix struct {
	hold          RecordHold
	action        string
	reason        string
	worker, actor string
	rounds        int64
}

func insertRecordFix(ctx context.Context, tx *sql.Tx, f recordFix, at string) error {
	_, err := tx.ExecContext(ctx, `INSERT INTO review_record_fixes(project_id,pull_number,record,channel,operation_id,action,reason,worker_id,actor_id,round_revision,kept_json,fixed_at) VALUES(?,?,?,?,?,?,?,?,?,?,?,?)`,
		f.hold.ProjectID, f.hold.PullNumber, f.hold.Record, f.hold.Channel, f.hold.OperationID, f.action, f.reason, f.worker, f.actor, f.rounds, f.hold.kept, at)
	return err
}
