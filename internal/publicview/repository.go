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
	confirmed time.Time // when GitHub last gave an answer
	next      time.Time // when to ask again
	asking    chan struct{}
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
	if r.read == nil || repository == "" {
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
		go r.ask(answer, repository, id)
	}
	asking := answer.asking
	trusted := answer.public && now.Sub(answer.confirmed) < repositoryTrust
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
	return answer.public && r.now().Sub(answer.confirmed) < repositoryTrust
}

func (r *repositories) ask(answer *repositoryAnswer, repository string, id int64) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	found, public, err := r.read(ctx, repository)
	var failure *core.Error
	gone := errors.As(err, &failure) && failure.Status == 404
	r.mu.Lock()
	defer r.mu.Unlock()
	now := r.now()
	if err == nil || gone {
		answer.public, answer.confirmed, answer.next = err == nil && public && found == id, now, now.Add(repositoryFresh)
	} else {
		answer.next = now.Add(repositoryRetry)
	}
	close(answer.asking)
	answer.asking = nil
}
