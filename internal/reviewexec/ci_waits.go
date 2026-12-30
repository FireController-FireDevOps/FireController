package reviewexec

import (
	"context"
	"database/sql"
	"errors"
	"log/slog"
	"net/http"
	"slices"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/core"
	"github.com/FireController-FireDevOps/FireController/internal/reviewprovider"
	"github.com/FireController-FireDevOps/FireController/internal/reviews"
)

// settleCIWaits remembers each target whose wait ended before CI settled, so
// the worker gets the result as an inbox message, and forgets a target whose
// result this wait returned. It applies to workers with write access; a wait
// that ends in an error or a lost connection counts as ended early.
func (e *Engine) settleCIWaits(ctx context.Context, scope core.Scope, targets []CIWatchTarget, result CIWatchResult, started time.Time) {
	if scope.WorkerID == "" {
		return
	}
	e.lifecycleMu.RLock()
	if e.lifecycleSchedule != nil {
		e.lifecycleSchedule.recordCIAnswers(scope, result)
	}
	e.lifecycleMu.RUnlock()
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
	defer cancel()
	err := e.store.WriteAfterRead(ctx, scope, func(ctx context.Context, tx *sql.Tx) error {
		for _, target := range targets {
			head, returned := target.HeadSHA, false
			for _, item := range result.Targets {
				if item.PullNumber == target.PullNumber {
					returned = item.State == "passed" || item.State == "failed"
					if head == "" {
						head = item.ObservedHeadSHA
					}
				}
			}
			if !sha.MatchString(head) {
				continue
			}
			var err error
			if returned {
				err = reviews.ForgetCIWait(ctx, tx, scope, scope.WorkerID, target.PullNumber, head)
			} else {
				err = reviews.RememberCIWait(ctx, tx, scope, scope.WorkerID, target.PullNumber, head, started)
			}
			if err != nil {
				return err
			}
		}
		return nil
	})
	var refused *core.Error
	if err != nil && !(errors.As(err, &refused) && refused.Status < 500) {
		slog.Warn("CI wait was not remembered; its result goes to the PR's assigned worker", "error", err)
	}
}

// codeChangeHeader opts a wait response into failed_without_code_change.
// Strict older clients never send it, so their response shapes stay unchanged.
const codeChangeHeader = "X-FC-CI-Code-Change"

// labelFailuresWithoutChange keeps the label only where the head's CI pass was
// announced against the same base, the proof the inbox message uses. Anything
// else, a failed read included, stays an ordinary failure.
func (e *Engine) labelFailuresWithoutChange(r *http.Request, scope core.Scope, items []CIWatchItem) {
	requested := len(r.Header.Values(codeChangeHeader)) == 1 && r.Header.Get(codeChangeHeader) == "1"
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), 2*time.Second)
	defer cancel()
	for i := range items {
		item := &items[i]
		if !item.FailedWithoutCodeChange {
			continue
		}
		passed := false
		if requested && item.State == "failed" {
			if err := e.store.Read(ctx, scope, func(ctx context.Context, tx *sql.Tx) (err error) {
				passed, err = reviews.CIPassAnnounced(ctx, tx, scope.ProjectID, item.PullNumber, item.ObservedHeadSHA, item.ObservedBaseSHA)
				return err
			}); err != nil {
				passed = false
			}
		}
		item.FailedWithoutCodeChange = passed
	}
}

// ciAnswer is one result a CI wait returned to a worker. The lifecycle read
// that announces the same result can come minutes later, so answers are kept in
// memory that long; a restart can only cost one repeated message.
type ciAnswer struct {
	project, worker, head string
	number                int64
}

type ciAnswered struct {
	state string
	at    time.Time
}

const ciAnswerLifetime = 30 * time.Minute

func ciAnswerState(state string) string {
	switch state {
	case "passed":
		return "success"
	case "failed":
		return "failure"
	}
	return ""
}

func (s *lifecycleSchedule) recordCIAnswers(scope core.Scope, result CIWatchResult) {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.options.Now()
	for key, answer := range s.ciAnswers {
		if now.Sub(answer.at) > ciAnswerLifetime {
			delete(s.ciAnswers, key)
		}
	}
	for _, item := range result.Targets {
		if state := ciAnswerState(item.State); state != "" {
			if s.ciAnswers == nil {
				s.ciAnswers = map[ciAnswer]ciAnswered{}
			}
			s.ciAnswers[ciAnswer{scope.ProjectID, scope.WorkerID, item.ObservedHeadSHA, item.PullNumber}] = ciAnswered{state, now}
		}
	}
}

// openCIWaiters splits the workers with an open or just answered CI wait on the
// observed head by whether the wait itself gives them the settled result.
func (s *lifecycleSchedule) openCIWaiters(target lifecycleTarget, o reviewprovider.CIObservation, settled string) (answered, waiting []string) {
	item, valid := lifecycleCIWatchItem(target.project, o)
	returns := valid && ciAnswerState(item.State) == settled
	s.mu.Lock()
	defer s.mu.Unlock()
	add := func(answers bool, worker string) {
		list := &waiting
		if answers {
			list = &answered
		}
		if !slices.Contains(*list, worker) {
			*list = append(*list, worker)
		}
	}
	for key, answer := range s.ciAnswers {
		if key.project == target.project && key.number == target.number && key.head == o.Target.HeadSHA && s.options.Now().Sub(answer.at) <= ciAnswerLifetime {
			add(answer.state == settled, key.worker)
		}
	}
	for sub := range s.watchers {
		if sub.scope.ProjectID != target.project || sub.scope.WorkerID == "" {
			continue
		}
		for _, wanted := range sub.targets {
			if wanted.PullNumber != target.number || wanted.HeadSHA != o.Target.HeadSHA {
				continue
			}
			// A wait for a changed result may stay open on this one.
			add(returns && wanted.AfterObservationKey == "", sub.scope.WorkerID)
		}
	}
	return answered, waiting
}
