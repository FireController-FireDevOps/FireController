package core

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"
)

// WritableByLoginSQL is true when a login's credential can change a project now.
// Both arguments are SQL expressions.
func WritableByLoginSQL(principal, project string) string {
	return `EXISTS(SELECT 1 FROM credentials pc WHERE pc.principal_id=` + principal + ` AND pc.revoked=0
		AND NOT EXISTS(SELECT 1 FROM connector_credentials pb WHERE pb.credential_id=pc.id)
		AND (pc.is_admin=1 OR EXISTS(SELECT 1 FROM grants pg WHERE pg.credential_id=pc.id AND pg.project_id=` + project + ` AND pg.can_read=1 AND pg.can_write=1)))`
}

// WritableByUserSQL is true when a person is on a project: they have signed in,
// and a login of theirs can change it now.
func WritableByUserSQL(user, project string) string {
	return `EXISTS(SELECT 1 FROM user_logins pl WHERE pl.user_id=` + user + ` AND ` + WritableByLoginSQL("pl.principal_id", project) + `)`
}

// EnsureLoginUser returns the person behind a website login. It makes them the
// first time they do something in their own name: give it, answer, message an
// agent or turn on notifications. Reading the website makes nobody, because
// agents open it too, to look at pages. A CLI, MCP or connector credential on its
// own is never a person, so call it only for a browser session.
func EnsureLoginUser(ctx context.Context, tx *sql.Tx, principal string) (id, name string, err error) {
	err = tx.QueryRowContext(ctx, `SELECT u.id,u.name FROM user_logins l JOIN users u ON u.id=l.user_id WHERE l.principal_id=?`, principal).Scan(&id, &name)
	if !errors.Is(err, sql.ErrNoRows) {
		return id, name, err
	}
	if name, err = newUserName(ctx, tx); err != nil {
		return "", "", err
	}
	id, at := NewID("user"), time.Now().UTC().Format(time.RFC3339Nano)
	if _, err = tx.ExecContext(ctx, `INSERT INTO users(id,name,created_at,actor_id) VALUES(?,?,?,?)`, id, name, at, principal); err != nil {
		return "", "", err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO user_logins(principal_id,user_id,linked_at) VALUES(?,?,?)`, principal, id, at)
	return id, name, err
}

// Everyone addresses all the people on a project, so nobody can be called that.
const Everyone = "everyone"

// UserNameTaken is true for a name a person can't have: agents name people by
// name, so somebody else's is refused, and so is the word for all of them.
func UserNameTaken(ctx context.Context, tx *sql.Tx, name, self string) (bool, error) {
	if strings.EqualFold(name, Everyone) {
		return true, nil
	}
	// SQLite only folds the case of ASCII letters.
	rows, err := tx.QueryContext(ctx, `SELECT name FROM users WHERE id<>?`, self)
	if err != nil {
		return false, err
	}
	defer rows.Close()
	for rows.Next() {
		var other string
		if err := rows.Scan(&other); err != nil {
			return false, err
		}
		if strings.EqualFold(name, other) {
			return true, nil
		}
	}
	return false, rows.Err()
}

// newUserName is "User N", with the first free number. The login's label is never
// a name: it says what the login is for, not who is using it.
func newUserName(ctx context.Context, tx *sql.Tx) (string, error) {
	// Scan once inside the writer, even if all the low numbers are in use.
	// Fold the prefix as UserNameTaken does. The suffix must match exactly,
	// so "User 01" still leaves "User 1" available.
	rows, err := tx.QueryContext(ctx, `SELECT name FROM users WHERE id<>''`)
	if err != nil {
		return "", err
	}
	defer rows.Close()
	taken := make(map[string]bool)
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return "", err
		}
		if prefix, number, ok := strings.Cut(name, " "); ok && strings.EqualFold(prefix, "User") {
			taken[number] = true
		}
	}
	if err := rows.Err(); err != nil {
		return "", err
	}
	for n := 1; ; n++ {
		if number := strconv.Itoa(n); !taken[number] {
			return "User " + number, nil
		}
	}
}

// UserNeedsName is true while a person has never said what to call them: they
// have the plain name they started with, or their login's label, which people
// got before.
func UserNeedsName(ctx context.Context, tx *sql.Tx, principal, name string) (bool, error) {
	if number, plain := strings.CutPrefix(name, "User "); plain {
		if _, err := strconv.ParseUint(number, 10, 32); err == nil {
			return true, nil
		}
	}
	var label string
	err := tx.QueryRowContext(ctx, `SELECT l.label FROM credential_labels l JOIN credentials c ON c.id=l.credential_id WHERE c.principal_id=?`, principal).Scan(&label)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	return err == nil && name == strings.Join(strings.Fields(label), " "), err
}

// ReadBrowserWritableProjects reads from every project the signed-in person can
// change now, however many there are: their inbox covers them all, while the
// project switcher holds eight. A project the sign-in opened as read-only stays
// out. A sign-in without project switching has only its own project. The list and
// what is read from it share one transaction, so access that has been taken away
// can't still show anything.
func (s *Store) ReadBrowserWritableProjects(r *http.Request, read func(context.Context, *sql.Tx, []string) error) error {
	source, claims, err := s.browserScope(r)
	if err != nil {
		return err
	}
	return s.Read(r.Context(), source, func(ctx context.Context, tx *sql.Tx) error {
		projects, err := s.browserWritableProjects(ctx, tx, source, claims, "")
		if err != nil {
			return err
		}
		return read(ctx, tx, projects)
	})
}

// browserWritableProjects returns those projects, or just only when it is one.
func (s *Store) browserWritableProjects(ctx context.Context, tx *sql.Tx, source Scope, claims browserSessionClaims, only string) ([]string, error) {
	out := []string{}
	if claims.Picture {
		return out, nil
	}
	saved, valid := browserProjectGrants(claims)
	if !valid {
		return nil, Fail("unauthorized", "A valid browser session is required; connect again.", 401)
	}
	readOnly := map[string]bool{claims.ProjectID: !claims.AllowWrites}
	for _, grant := range saved {
		readOnly[grant.id] = !grant.writes
	}
	rows, err := tx.QueryContext(ctx, `SELECT p.id FROM projects p WHERE (?2='' OR p.id=?2) AND NOT EXISTS(SELECT 1 FROM project_archives a WHERE a.project_id=p.id)
		AND `+WritableByLoginSQL("?1", "p.id")+` ORDER BY p.id`, source.PrincipalID, only)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		if !readOnly[id] && (claims.ProjectGrants != "" || id == claims.ProjectID) {
			out = append(out, id)
		}
	}
	return out, rows.Err()
}
