package inbox

import (
	"context"
	"database/sql"
	"errors"
	"strconv"
	"strings"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/core"
)

// prunableConversations selects conversations whose every message is older
// than the cutoff and acknowledged by its recipient, and that no coordination
// import names. A reply its person has not read yet keeps the conversation, as
// long as that person is still on the project.
var prunableConversations = `SELECT c.id,c.project_id FROM inbox_conversations c
WHERE (c.project_id,c.id)>(?1,?2)
AND NOT EXISTS(SELECT 1 FROM inbox_messages m WHERE m.project_id=c.project_id AND m.conversation_id=c.id AND (coalesce(julianday(replace(m.created_at,',','.'))<julianday(?3),0)=0
 OR NOT EXISTS(SELECT 1 FROM inbox_recipient_state r WHERE r.project_id=m.project_id AND r.message_id=m.id AND r.worker_id=m.recipient_worker_id AND r.acknowledged=1)
 OR EXISTS(SELECT 1 FROM events e WHERE e.project_id=m.project_id AND e.resource_id=m.id
 AND e.event_type IN ('message.sent','message.seen','message.acknowledged')
 AND coalesce(julianday(replace(e.created_at,',','.'))<julianday(?4),0)=0)))
AND NOT EXISTS(SELECT 1 FROM page_question_people o JOIN page_questions q ON q.project_id=o.project_id AND q.conversation_id=o.conversation_id
 JOIN page_replies r ON r.project_id=q.project_id AND r.question_id=q.message_id AND r.read=0
 WHERE o.project_id=c.project_id AND o.conversation_id=c.id AND ` + core.WritableByUserSQL("o.user_id", "o.project_id") + `)
@IMPORTS
ORDER BY c.project_id,c.id LIMIT ?5`

const conversationPruneBatch = 50

// PruneAcknowledgedConversations applies one cutoff to both messages and events.
func PruneAcknowledgedConversations(ctx context.Context, store *core.Store, cutoff time.Time, dryRun bool) (map[string]int64, error) {
	return PruneConversationsBefore(ctx, store, cutoff, cutoff, dryRun)
}

// PruneConversationsBefore lets scheduled maintenance use the message retention
// horizon and the event replay window independently. Even a very old message
// can have a recent acknowledgement or forwarding event.
func PruneConversationsBefore(ctx context.Context, store *core.Store, cutoff, eventCutoff time.Time, dryRun bool) (map[string]int64, error) {
	report := map[string]int64{}
	if store == nil {
		return report, core.Fail("validation_failed", "Use a store.", 400)
	}
	// Attention and coordination imports are later, optional schemas.
	var installed, attention, imports bool
	if err := store.DB().QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM sqlite_schema WHERE type='table' AND name='inbox_conversations'),EXISTS(SELECT 1 FROM sqlite_schema WHERE type='table' AND name='inbox_attention'),EXISTS(SELECT 1 FROM sqlite_schema WHERE type='table' AND name='coordination_import_messages')`).Scan(&installed, &attention, &imports); err != nil || !installed {
		return report, err
	}
	list := strings.Replace(prunableConversations, "@IMPORTS", "", 1)
	if imports {
		list = strings.Replace(prunableConversations, "@IMPORTS", "AND NOT EXISTS(SELECT 1 FROM coordination_import_messages i WHERE i.project_id=c.project_id AND i.conversation_id=c.id)", 1)
	}
	at := cutoff.UTC().Format(time.RFC3339Nano)
	replay := eventCutoff.UTC().Format(time.RFC3339Nano)
	afterProject, afterID := "", ""
	for {
		if err := ctx.Err(); err != nil {
			return report, err
		}
		batch := map[string]int64{}
		var lastProject, lastID string
		var seen int
		run := func(ctx context.Context, tx *sql.Tx) error {
			clear(batch)
			lastProject, lastID, seen = "", "", 0
			rows, err := tx.QueryContext(ctx, list, afterProject, afterID, at, replay, conversationPruneBatch)
			if err != nil {
				return err
			}
			byProject := map[string][]any{}
			for rows.Next() {
				var id, project string
				if err = rows.Scan(&id, &project); err != nil {
					rows.Close()
					return err
				}
				byProject[project] = append(byProject[project], id)
				lastProject, lastID = project, id
				seen++
			}
			if err = errors.Join(rows.Err(), rows.Close()); err != nil {
				return err
			}
			for project, ids := range byProject {
				marks := strings.TrimSuffix(strings.Repeat("?,", len(ids)), ",")
				messages := `SELECT id FROM inbox_messages WHERE project_id=?1 AND conversation_id IN (` + marks + `)`
				// Numbered parameters: ?1 is the project, the rest the conversation IDs.
				messages = numberAfterFirst(messages)
				args := append([]any{project}, ids...)
				for _, step := range []struct{ table, where string }{
					{"events", `project_id=?1 AND event_type IN ('message.sent','message.seen','message.acknowledged') AND resource_id IN (` + messages + `)`},
					{"inbox_attention", `project_id=?1 AND message_id IN (` + messages + `)`},
					{"inbox_recipient_state", `project_id=?1 AND message_id IN (` + messages + `)`},
					{"inbox_messages", numberAfterFirst(`project_id=?1 AND conversation_id IN (` + marks + `)`)},
					{"inbox_conversations", numberAfterFirst(`project_id=?1 AND id IN (` + marks + `)`)},
				} {
					if step.table == "inbox_attention" && !attention {
						continue
					}
					var n int64
					if dryRun {
						if err = tx.QueryRowContext(ctx, `SELECT count(*) FROM `+step.table+` WHERE `+step.where, args...).Scan(&n); err != nil {
							return err
						}
					} else {
						res, err := tx.ExecContext(ctx, `DELETE FROM `+step.table+` WHERE `+step.where, args...)
						if err != nil {
							return err
						}
						if n, err = res.RowsAffected(); err != nil {
							return err
						}
					}
					batch[step.table] += n
				}
			}
			return nil
		}
		var err error
		if dryRun {
			err = func() error {
				tx, err := store.DB().BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
				if err != nil {
					return err
				}
				defer tx.Rollback()
				return run(ctx, tx)
			}()
		} else {
			err = store.BackgroundWrite(ctx, run)
		}
		if err != nil {
			return report, err
		}
		for table, n := range batch {
			report[table] += n
		}
		if seen < conversationPruneBatch {
			return report, nil
		}
		afterProject, afterID = lastProject, lastID
	}
}

// numberAfterFirst numbers the bare ? placeholders of a clause from ?2 on.
func numberAfterFirst(clause string) string {
	var b strings.Builder
	next := 2
	for i := 0; i < len(clause); i++ {
		if clause[i] == '?' && (i+1 == len(clause) || clause[i+1] < '0' || clause[i+1] > '9') {
			b.WriteString("?" + strconv.Itoa(next))
			next++
			continue
		}
		b.WriteByte(clause[i])
	}
	return b.String()
}
