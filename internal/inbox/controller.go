package inbox

import (
	"context"
	"database/sql"
	"net/http"
	"unicode/utf8"

	"github.com/FireController-FireDevOps/FireController/internal/core"
)

func originRead(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Add("Vary", core.InboxOriginHeader)
		next(w, r.WithContext(core.WithControllerInbox(r.Context(), core.RequestsControllerInbox(r))))
	}
}
func originFilter(ctx context.Context, filter string) string {
	if core.IncludesControllerInbox(ctx) {
		return filter + ":origin=controller-v1"
	}
	return filter
}
func originSQL(ctx context.Context, prefix string) string {
	if core.IncludesControllerInbox(ctx) {
		return ""
	}
	return " AND " + prefix + "origin_kind='worker'"
}
func wireOrigin(stored string) string {
	if stored == "worker" {
		return ""
	}
	return stored
}
func validMessageOrigin(origin, sender string) bool {
	return origin == "controller" && sender == "" || origin == "" && cleanID(sender) && utf8.ValidString(sender)
}

// PublishControllerMessage is for trusted internal producers inside their owning
// transaction. Keys must include a stable, producer-owned namespace; retries
// retain the same key across acting credentials. Empty ID with nil error means
// a retired recipient was skipped.
// Scope retains the actual service actor; it does not impersonate a worker.
func PublishControllerMessage(ctx context.Context, tx *sql.Tx, scope core.Scope, key, recipientWorkerID, body string) (string, error) {
	return publishControllerMessage(ctx, tx, scope, key, recipientWorkerID, body, false)
}

// PublishControllerMessageOnce is for one-time notices whose body carries a
// live fact (such as GitHub's merge state) that can differ when the same event
// is observed again: an existing message under the key is the delivery, so a
// later observation is not a conflict. A conflict here used to fail the whole
// lifecycle sync transaction and stop the CI observer.
func PublishControllerMessageOnce(ctx context.Context, tx *sql.Tx, scope core.Scope, key, recipientWorkerID, body string) (string, error) {
	return publishControllerMessage(ctx, tx, scope, key, recipientWorkerID, body, true)
}

func publishControllerMessage(ctx context.Context, tx *sql.Tx, scope core.Scope, key, recipientWorkerID, body string, once bool) (string, error) {
	return core.PublishControllerInboxMessage(ctx, tx, scope, key, recipientWorkerID, body, once)
}

func controllerMessageIdentifiers(project, recipient, key string) (string, string) {
	return core.ControllerInboxMessageIdentifiers(project, recipient, key)
}
