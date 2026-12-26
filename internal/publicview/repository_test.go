package publicview

import (
	"context"
	"testing"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/core"
)

func TestRepositoryMustStayPublic(t *testing.T) {
	now := time.Now()
	var id int64 = 7
	public := true
	var failure error
	asked := 0
	r := &repositories{now: func() time.Time { return now }, answers: map[string]*repositoryAnswer{}, read: func(context.Context, string) (int64, bool, error) {
		asked++
		return id, public, failure
	}}
	check := func(name string, want bool) {
		t.Helper()
		// The first look after an answer expires may still use the old one.
		r.public(t.Context(), "owner/repository", 7)
		for i := 0; i < 200; i++ {
			r.mu.Lock()
			asking := r.answers["owner/repository"].asking
			r.mu.Unlock()
			if asking == nil {
				break
			}
			<-asking
		}
		if got := r.public(t.Context(), "owner/repository", 7); got != want {
			t.Fatalf("%s: public is %v", name, got)
		}
	}
	check("public", true)
	if asked != 1 {
		t.Fatalf("asked %d times", asked)
	}
	now, failure = now.Add(repositoryFresh), core.Fail("provider_unavailable", "", 503)
	check("GitHub is down for a while", true)
	now = now.Add(repositoryTrust)
	check("GitHub is down for long", false)
	now, failure = now.Add(repositoryFresh), nil
	check("back", true)
	now, public = now.Add(repositoryFresh), false
	check("made private", false)
	now, public, id = now.Add(repositoryFresh), true, 8
	check("another repository with the same name", false)
	now, id = now.Add(repositoryFresh), 7
	check("public again", true)
	now, failure = now.Add(repositoryFresh), core.Fail("repository_not_found", "", 404)
	check("deleted, or hidden from us", false)
	if (&repositories{now: time.Now}).public(t.Context(), "owner/repository", 7) {
		t.Fatal("public without asking anyone")
	}
}

func TestRepositoryChecksEveryCallerAgainstGitHubID(t *testing.T) {
	for _, first := range []int64{7, 8} {
		calls := 0
		r := &repositories{now: time.Now, answers: map[string]*repositoryAnswer{}, read: func(context.Context, string) (int64, bool, error) {
			calls++
			return 7, true, nil
		}}
		for _, id := range []int64{first, 15 - first} {
			if got := r.public(t.Context(), "owner/repository", id); got != (id == 7) {
				t.Errorf("after %d, ID %d public = %v", first, id, got)
			}
		}
		if calls != 1 {
			t.Fatalf("checked the same name %d times", calls)
		}
	}
}
