package jobs

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/apiroutes"
	"github.com/FireController-FireDevOps/FireController/internal/core"
	"github.com/FireController-FireDevOps/FireController/internal/inbox"
)

// Which person a question goes to, and who asked for a job. A person is on a
// project when they have signed in and their login can change it now, so this is
// worked out from current access every time. See docs/job-questions.md.

const maxPersonBytes = 128

// peopleListed is how many people a list names.
const peopleListed = 100

// jobPeopleHeader asks for asked_by on a job read. Older clients refuse fields
// they don't know.
const jobPeopleHeader = "X-FC-Job-People"

// withoutWriters leaves out who wrote each reply, for the same reason.
func withoutWriters(questions *[]jobQuestion) {
	for _, question := range *questions {
		for i := range question.Replies {
			question.Replies[i].UserID = ""
		}
	}
}

func wantsJobPeople(r *http.Request) bool { return r.Header.Get(jobPeopleHeader) == "1" }

type peopleList struct {
	ProjectID string         `json:"project_id"`
	Items     []questionUser `json:"items"`
}

// projectPeople lists who is on the project. A limit of -1 lists everybody.
func projectPeople(ctx context.Context, tx *sql.Tx, project string, limit int) ([]questionUser, error) {
	rows, err := tx.QueryContext(ctx, `SELECT u.id,u.name FROM users u WHERE `+core.WritableByUserSQL("u.id", "?1")+` ORDER BY u.name COLLATE NOCASE,u.id LIMIT ?2`, project, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []questionUser{}
	for rows.Next() {
		var user questionUser
		if err := rows.Scan(&user.ID, &user.Name); err != nil {
			return nil, err
		}
		out = append(out, user)
	}
	return out, rows.Err()
}

func listPeople(store *core.Store) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		scope, err := apiroutes.Authorize(store, r)
		if err == nil {
			_, err = core.QueryKeys(r, "invalid_query")
		}
		out := peopleList{ProjectID: scope.ProjectID}
		if err == nil {
			err = store.Read(r.Context(), scope, func(ctx context.Context, tx *sql.Tx) error {
				var err error
				out.Items, err = projectPeople(ctx, tx, scope.ProjectID, peopleListed)
				return err
			})
		}
		if err != nil {
			core.WriteError(w, err)
			return
		}
		core.WriteJSON(w, http.StatusOK, out)
	}
}

// findPerson finds someone on the project by name or ID. A refusal names who is
// on it, so an agent can correct itself. It never guesses between two people.
func findPerson(ctx context.Context, tx *sql.Tx, project, wanted string) (*questionUser, error) {
	people, err := projectPeople(ctx, tx, project, -1)
	if err != nil {
		return nil, err
	}
	var found *questionUser
	names, ids := []string{}, []string{}
	for _, person := range people {
		if person.ID == wanted {
			return &person, nil
		}
		if strings.EqualFold(person.Name, wanted) {
			found, ids = &person, append(ids, person.ID)
		}
		names = append(names, person.Name)
	}
	if len(ids) > 1 {
		return nil, core.Fail("person_unclear", "More than one person has that name. Use an ID instead: "+strings.Join(ids[:min(len(ids), 10)], ", ")+".", http.StatusConflict)
	}
	if found != nil {
		return found, nil
	}
	who := "Nobody has signed in who can change it."
	if len(names) > 0 {
		who = "On it: " + shortText(strings.Join(names, ", "), 300) + "."
	}
	return nil, core.Fail("person_not_on_project", "That person is not on this project. "+who, http.StatusConflict)
}

func personOnProject(ctx context.Context, q queryer, project, user string) (bool, error) {
	var found bool
	err := q.QueryRowContext(ctx, `SELECT `+core.WritableByUserSQL("?1", "?2"), user, project).Scan(&found)
	return found, err
}

// questionAddressee picks who a new question is for: the person the agent named,
// else whoever asked for the job, else everyone on the project, which is "". It
// stays with the requester when they have left the project: nobody else gets their
// decision unasked, and tellAwayQuestions tells the agent.
func questionAddressee(ctx context.Context, tx *sql.Tx, project, job, named string) (string, error) {
	if strings.EqualFold(named, core.Everyone) {
		return "", nil
	}
	if named != "" {
		person, err := findPerson(ctx, tx, project, named)
		if err != nil {
			return "", err
		}
		return person.ID, nil
	}
	requester, err := readRequester(ctx, tx, project, job)
	if err != nil || requester == nil {
		return "", err
	}
	return requester.ID, nil
}

// readRequester is the person recorded as having asked for the job, or nil.
func readRequester(ctx context.Context, q queryer, project, job string) (*questionUser, error) {
	return readUser(ctx, q, `SELECT u.id,u.name FROM job_requesters r JOIN users u ON u.id=r.user_id WHERE r.project_id=? AND r.job_id=?`, project, job)
}

// setRequester records who asked for a job, or clears it when wanted is empty.
func setRequester(ctx context.Context, tx *sql.Tx, scope core.Scope, job, wanted, at string) (bool, error) {
	current, err := readRequester(ctx, tx, scope.ProjectID, job)
	if err != nil {
		return false, err
	}
	if wanted == "" {
		_, err = tx.ExecContext(ctx, `DELETE FROM job_requesters WHERE project_id=? AND job_id=?`, scope.ProjectID, job)
		return current != nil, err
	}
	person, err := findPerson(ctx, tx, scope.ProjectID, wanted)
	if err != nil {
		return false, err
	}
	if current != nil && current.ID == person.ID {
		return false, nil
	}
	_, err = tx.ExecContext(ctx, `INSERT OR REPLACE INTO job_requesters(project_id,job_id,user_id,worker_id,actor_id,set_at) VALUES(?,?,?,?,?,?)`,
		scope.ProjectID, job, person.ID, scope.WorkerID, scope.PrincipalID, at)
	return err == nil, err
}

func validPerson(name string) bool {
	return validCheckpointText(name, maxPersonBytes, false) && !strings.ContainsAny(name, "\r\n\t")
}

// queueQuestionPushes saves a notification for each device of everyone the
// question is for. Whether it is still wanted is checked again before sending.
// Queuing one again always changes its created_at, so the result of an older send
// can't settle it.
func queueQuestionPushes(ctx context.Context, tx *sql.Tx, project, question, user string) error {
	now := time.Now().Unix()
	_, err := tx.ExecContext(ctx, `INSERT INTO question_pushes(project_id,question_id,device_id,due_at,created_at)
		SELECT ?1,?2,d.id,?3,?3 FROM user_devices d WHERE (?4='' OR d.user_id=?4) AND `+core.WritableByLoginSQL("d.principal_id", "?1")+`
		ON CONFLICT(project_id,question_id,device_id) DO UPDATE SET attempts=0,due_at=excluded.due_at,created_at=max(excluded.created_at,created_at+1)`, project, question, now, user)
	return err
}

// awayReader is the agent to tell about question q: whoever has its job, else
// whoever asked. It is null while both are gone.
const awayReader = `(SELECT w.id FROM workers w JOIN jobs h ON h.project_id=q.project_id AND h.id=q.job_id
	WHERE w.project_id=q.project_id AND w.id IN (h.worker_id,q.worker_id) AND NOT EXISTS(SELECT 1 FROM worker_retirements r WHERE r.project_id=w.project_id AND r.worker_id=w.id)
	ORDER BY w.id IS NOT h.worker_id LIMIT 1)`

// tellAwayQuestions tells a job's agent when the person its question waits for
// can no longer change the project. The question is never passed to somebody else
// by itself: the agent asks someone who can decide. Each loss is told once, and
// the away mark that ensures it is saved with the message. While neither the
// job's agent nor the one that asked is active, it waits for the job's next one.
func tellAwayQuestions(ctx context.Context, tx *sql.Tx) error {
	access := core.WritableByUserSQL("coalesce(q.taken_by,q.user_id)", "q.project_id")
	const waiting = `q.state IN ('open','replied') AND coalesce(q.taken_by,q.user_id) IS NOT NULL
		AND NOT EXISTS(SELECT 1 FROM project_archives a WHERE a.project_id=q.project_id)`
	if _, err := tx.ExecContext(ctx, `UPDATE job_questions AS q SET away=0 WHERE q.away=1 AND `+waiting+` AND `+access); err != nil {
		return err
	}
	rows, err := tx.QueryContext(ctx, `SELECT q.project_id,q.id,q.job_id,j.title,`+awayReader+`,u.name,q.question,q.revision
		FROM job_questions q JOIN jobs j ON j.project_id=q.project_id AND j.id=q.job_id JOIN users u ON u.id=coalesce(q.taken_by,q.user_id)
		WHERE q.away=0 AND `+waiting+` AND NOT `+access+` AND `+awayReader+` IS NOT NULL ORDER BY q.project_id,q.created_at LIMIT 20`)
	if err != nil {
		return err
	}
	type away struct {
		project, id, job, title, worker, person, question string
		revision                                          int64
	}
	var found []away
	for rows.Next() {
		var q away
		if err := rows.Scan(&q.project, &q.id, &q.job, &q.title, &q.worker, &q.person, &q.question, &q.revision); err != nil {
			rows.Close()
			return err
		}
		found = append(found, q)
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		return err
	}
	for _, q := range found {
		scope := core.Scope{ProjectID: q.project, PrincipalID: "service-questions"}
		if _, err := inbox.PublishControllerMessage(ctx, tx, scope, "job-question-away:"+core.NewID("notice"), q.worker,
			fmt.Sprintf("%s can no longer change this project, so nobody can answer a question on job %s (%s).\n\nQuestion %s: %s\n\nSend it to someone who can decide, with job_question_update (action send_to, for_user a name from people_list or everyone, expected_revision %d), or withdraw it.",
				q.person, q.job, q.title, q.id, q.question, q.revision)); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE job_questions SET away=1 WHERE project_id=? AND id=?`, q.project, q.id); err != nil {
			return err
		}
	}
	return nil
}
