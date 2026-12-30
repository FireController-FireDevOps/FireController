package core

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"net/http"
)

// visitorPrincipal owns the paging cursors of signed-out visitors. No
// credential or grant can have this name, because it isn't an identity.
const visitorPrincipal = "visitor"

type visitorKey struct{}

// WithVisitor lets the next in-process read of one published project run
// without a credential. Nothing in a request can set it: only a server handler
// that filters the answer before sending it may call this. The resulting scope
// reads one published, unarchived project and can do nothing else, and that is
// checked again inside every read transaction.
func WithVisitor(ctx context.Context, project string) context.Context {
	return context.WithValue(ctx, visitorKey{}, project)
}

func (s *Store) visitorScope(r *http.Request, permission string) (Scope, bool, error) {
	project, ok := r.Context().Value(visitorKey{}).(string)
	if !ok {
		return Scope{}, false, nil
	}
	if r.Method != http.MethodGet || permission != "read" || project == "" || r.PathValue("project_id") != project {
		return Scope{}, true, visitorForbidden()
	}
	scope := Scope{visitor: true, PrincipalID: visitorPrincipal, ProjectID: project, instanceID: s.instanceID}
	return scope, true, s.authorize(r.Context(), s.db, scope, permission)
}

func visitorForbidden() error {
	return Fail("forbidden", "Visitors can only look at a published project.", http.StatusForbidden)
}

func checkVisitor(ctx context.Context, q querier, scope Scope, permission string) error {
	if permission != "read" || scope.admin || scope.instanceAdmin || scope.siteSettings || scope.WorkerID != "" || scope.tokenHash != "" || scope.sessionProject != "" || scope.ProjectID == "" {
		return visitorForbidden()
	}
	var published int
	err := q.QueryRowContext(ctx, `SELECT 1 FROM project_publications p WHERE p.project_id=? AND p.enabled=1 AND NOT EXISTS(SELECT 1 FROM project_archives a WHERE a.project_id=p.project_id)`, scope.ProjectID).Scan(&published)
	if errors.Is(err, sql.ErrNoRows) {
		return Fail("not_found", "The public project is unavailable.", http.StatusNotFound)
	}
	if err != nil {
		return storageError(err)
	}
	return nil
}

// SealVisitorCursor hides a paging cursor's contents, which name the project
// and the last item read, even when that item was left out of the answer.
func (s *Store) SealVisitorCursor(cursor string) (string, error) {
	seal, err := s.visitorCipher()
	if err != nil {
		return "", err
	}
	nonce := make([]byte, seal.NonceSize())
	if _, err = rand.Read(nonce); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(seal.Seal(nonce, nonce, []byte(cursor), nil)), nil
}

// OpenVisitorCursor returns the cursor sealed by SealVisitorCursor.
func (s *Store) OpenVisitorCursor(sealed string) (string, error) {
	invalid := Fail("validation_failed", "Read the first page again.", http.StatusBadRequest)
	data, err := base64.RawURLEncoding.DecodeString(sealed)
	if err != nil || len(sealed) > 8192 {
		return "", invalid
	}
	seal, err := s.visitorCipher()
	if err != nil {
		return "", err
	}
	if len(data) < seal.NonceSize() {
		return "", invalid
	}
	cursor, err := seal.Open(nil, data[:seal.NonceSize()], data[seal.NonceSize():], nil)
	if err != nil {
		return "", invalid
	}
	return string(cursor), nil
}

// VisitorAlias stands in for a private identifier in a visitor's answer. It is
// stable, so lists keep their keys, and can't be turned back into the original.
func (s *Store) VisitorAlias(id string) string {
	return hex.EncodeToString(s.visitorMAC("alias", id))[:32]
}

func (s *Store) visitorMAC(use, value string) []byte {
	mac := hmac.New(sha256.New, s.signingKey)
	_, _ = mac.Write([]byte("firecontroller/visitor/" + use + "/v1\x00" + value))
	return mac.Sum(nil)
}

func (s *Store) visitorCipher() (cipher.AEAD, error) {
	block, err := aes.NewCipher(s.visitorMAC("cursor", ""))
	if err != nil {
		return nil, err
	}
	return cipher.NewGCM(block)
}
