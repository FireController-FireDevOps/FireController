package publicview

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/core"
)

const (
	repositoryFresh = 10 * time.Minute
	// An outage at GitHub shouldn't empty the page, but a yes doesn't last.
	repositoryTrust = time.Hour
	repositoryRetry = time.Minute
	repositoryLimit = 256
)

// RepositoryPublic says whether anyone on the internet can read a repository,
// and which repository answered.
type RepositoryPublic func(ctx context.Context, repository string) (id int64, public bool, err error)

type repositoryAnswer struct {
	public    bool
	id        int64
	confirmed time.Time // when GitHub last gave an answer
	next      time.Time // when to ask again
	asking    chan struct{}
}

// The name can be reused. A cached or in-flight answer belongs only to
// the repository GitHub identified, regardless of which caller asked first.
func (a *repositoryAnswer) allows(id int64, now time.Time) bool {
	return a.public && a.id == id && now.Sub(a.confirmed) < repositoryTrust
}

// repositories remembers which projects' repositories are public. PR pages show
// nothing until GitHub has said so, and stop as soon as it says otherwise.
type repositories struct {
	read    RepositoryPublic
	now     func() time.Time
	mu      sync.Mutex
	answers map[string]*repositoryAnswer
}

func (r *repositories) public(ctx context.Context, repository string, id int64) bool {
	if r.read == nil || repository == "" || id <= 0 {
		return false
	}
	r.mu.Lock()
	answer := r.answers[repository]
	if answer == nil {
		if len(r.answers) >= repositoryLimit {
			clear(r.answers)
		}
		answer = &repositoryAnswer{}
		r.answers[repository] = answer
	}
	now := r.now()
	if answer.asking == nil && !now.Before(answer.next) {
		answer.asking = make(chan struct{})
		go r.ask(answer, repository)
	}
	asking := answer.asking
	trusted := answer.allows(id, now)
	r.mu.Unlock()
	if trusted || asking == nil {
		return trusted
	}
	select {
	case <-asking:
	case <-ctx.Done():
		return false
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return answer.allows(id, r.now())
}

func (r *repositories) ask(answer *repositoryAnswer, repository string) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	found, public, err := r.read(ctx, repository)
	var failure *core.Error
	gone := errors.As(err, &failure) && failure.Status == 404
	r.mu.Lock()
	defer r.mu.Unlock()
	now := r.now()
	if err == nil || gone {
		answer.id, answer.public = found, err == nil && public
		answer.confirmed, answer.next = now, now.Add(repositoryFresh)
	} else {
		answer.next = now.Add(repositoryRetry)
	}
	close(answer.asking)
	answer.asking = nil
}
