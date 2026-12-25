package inbox

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"errors"
	"fmt"
	"strings"

	"github.com/FireController-FireDevOps/FireController/internal/core"
)

// ContactFeedRecipient returns only the current inbox-eligible project contact.
// Missing optional Roles storage or an inactive contact means no delivery.
func ContactFeedRecipient(ctx context.Context, tx *sql.Tx, project string) (string, error) {
	var installed bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM metadata WHERE key='schema:project_roles')`).Scan(&installed); err != nil {
		return "", err
	}
	if !installed {
		return "", ValidateAbsentRolesSchema(ctx, tx)
	}
	if err := ValidateRolesSchema(ctx, tx); err != nil {
		return "", err
	}
	var worker string
	err := tx.QueryRowContext(ctx, `SELECT r.worker_id FROM project_roles r
 JOIN workers w ON w.project_id=r.project_id AND w.id=r.worker_id
 WHERE r.project_id=? AND r.role='contact' AND NOT EXISTS (
  SELECT 1 FROM worker_retirements d WHERE d.project_id=w.project_id AND d.worker_id=w.id
 )`, project).Scan(&worker)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	if !core.ValidMessageReplayID(worker) {
		return "", nil
	}
	return worker, nil
}

// PublishContactRed reuses the current authorized Controller-origin Inbox and
// event schemas. This message is an immutable fact, not current branch status.
func PublishContactRed(ctx context.Context, tx *sql.Tx, scope core.Scope, worker, branch, head, transition string, failed []string, overflow bool) (string, error) {
	names := make([]string, 0, 3)
	for _, check := range failed[:min(len(failed), 2)] {
		runes := []rune(strings.Join(strings.Fields(check), " "))
		names = append(names, string(runes[:min(len(runes), 48)]))
	}
	if len(failed) > 2 {
		names = append(names, fmt.Sprintf("%d more", len(failed)-2))
	}
	body := fmt.Sprintf("Branch %s is red at %s. Failed checks: %s.", branch, head[:min(len(head), 12)], strings.Join(names, ", "))
	if overflow {
		body += " The retained failure history is full; the prior failure set remains recorded."
	}
	key := fmt.Sprintf("contact:branch-red:%x", sha256.Sum256([]byte(branch+"\x00"+transition)))
	return PublishControllerMessageOnce(ctx, tx, scope, key, worker, body)
}
