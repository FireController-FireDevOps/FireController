package jobs_test

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"github.com/FireController-FireDevOps/FireController/internal/jobs"
)

func TestPreparedCheckpointProgressKeepsDecodedBoundsAcrossEncodings(t *testing.T) {
	for _, encoding := range []string{"UTF-8", "UTF-16le", "UTF-16be"} {
		t.Run(encoding, func(t *testing.T) {
			a := setupAPIWithEncoding(t, encoding)
			project := a.createProject("prepared-encoding", "example/prepared-encoding")
			item := preparedJobSnapshot()
			latest := &item.Checkpoints[0]
			latest.Done = strings.Repeat("Done 雪 ", 600)
			latest.Next = strings.Repeat("Next 春 ", 600)
			latest.Blocker = strings.Repeat("Wait é ", 310)
			earlier := &item.Checkpoints[1]
			// JSON escaping makes these ordinary text references wider on disk.
			earlier.Evidence = make([]string, 10)
			for i := range earlier.Evidence {
				earlier.Evidence[i] = strings.Repeat("<b>", 340)
			}

			tx, err := a.store.DB().BeginTx(t.Context(), nil)
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback()
			if err := jobs.InsertPreparedJob(t.Context(), tx, project, "encoded-job", item, []string{"encoding-latest", "encoding-earlier"}); err != nil {
				t.Fatal(err)
			}
			if err := tx.Commit(); err != nil {
				t.Fatal(err)
			}
			var done, next, blocker, rawEvidence string
			if err := a.store.DB().QueryRowContext(t.Context(), "SELECT summary,next,blocker FROM job_progress WHERE project_id=? AND job_id=?", project, "encoded-job").Scan(&done, &next, &blocker); err != nil {
				t.Fatal(err)
			}
			if done != latest.Done || next != latest.Next || blocker != latest.Blocker {
				t.Fatal("prepared progress changed the checkpoint text")
			}
			if err := a.store.DB().QueryRowContext(t.Context(), "SELECT evidence_json FROM job_progress_history WHERE project_id=? AND job_id=? AND actor_id=?", project, "encoded-job", earlier.ActorID).Scan(&rawEvidence); err != nil {
				t.Fatal(err)
			}
			var evidence []string
			if err := json.Unmarshal([]byte(rawEvidence), &evidence); err != nil || !reflect.DeepEqual(evidence, earlier.Evidence) {
				t.Fatal("prepared progress changed the evidence references", err)
			}
		})
	}
}
