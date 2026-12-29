package server_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"reflect"
	"testing"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/server"
)

func TestProjectFollowsRepositoryTransfer(t *testing.T) {
	f := setup(t)
	project := f.project(t, "owner/one")
	other := f.project(t, "owner/two")
	path := "/api/v1/projects/" + project + "/repository"
	writer := "writer-token-0123456789abcdef0123456789ab"
	f.grant(t, project, writer, true)
	require(t, request(f.handler, "POST", path, writer, "w1", "", `{"repository":"neworg/one"}`), 403)
	require(t, request(f.handler, "POST", path, f.admin, "b1", "", `{"repository":"no-slash"}`), 400)
	if failure, ok := require(t, request(f.handler, "POST", path, f.admin, "m1", "", `{"repository":"owner/two"}`), 409)["error"].(map[string]any); !ok || failure["code"] != "repository_identity_mismatch" {
		t.Fatal("other repository accepted:", failure)
	}
	calls := f.calls.Load()
	moved := require(t, request(f.handler, "POST", path, f.admin, "m2", "", `{"repository":"neworg/one"}`), 200)
	if moved["outcome"] != "updated" || moved["repository"] != "neworg/one" || moved["previous_repository"] != "owner/one" {
		t.Fatal("follow:", moved)
	}
	f.offline.Store(true)
	replay := require(t, request(f.handler, "POST", path, f.admin, "m2", "", `{"repository":"neworg/one"}`), 200)
	if !reflect.DeepEqual(moved, replay) || f.calls.Load() != calls+1 {
		t.Fatal("provider queried on exact receipt recovery", replay)
	}
	if failure, ok := require(t, request(f.handler, "POST", path, f.admin, "m2", "", `{"repository":"other/one"}`), 409)["error"].(map[string]any); !ok || failure["code"] != "idempotency_conflict" {
		t.Fatal(failure)
	}
	f.offline.Store(false)
	if again := require(t, request(f.handler, "POST", path, f.admin, "m3", "", `{"repository":"neworg/one"}`), 200); again["outcome"] != "unchanged" {
		t.Fatal("repeat:", again)
	}
	if got := require(t, request(f.handler, "GET", "/api/v1/projects/"+project, f.admin, "", "", ""), 200); got["repository"] != "neworg/one" {
		t.Fatal("project still shows", got["repository"])
	}
	require(t, request(f.handler, "POST", "/api/v1/projects/"+project+"/archive", f.admin, "archive", "", `{}`), 200)
	prior := f.calls.Load()
	require(t, request(f.handler, "POST", path, f.admin, "archived", "", `{"repository":"third/one"}`), 409)
	if f.calls.Load() != prior {
		t.Fatal("archived project reached provider")
	}
	if got := require(t, request(f.handler, "GET", "/api/v1/projects/"+other, f.admin, "", "", ""), 200); got["repository"] != "owner/two" {
		t.Fatal("other project changed", got["repository"])
	}
}

func TestProjectRepositoryTransferRejectsStaleConcurrentResolution(t *testing.T) {
	f := setup(t)
	project := f.project(t, "owner/one")
	path := "/api/v1/projects/" + project + "/repository"
	started, release := make(chan struct{}), make(chan struct{})
	defer close(release)
	handler := server.New(f.store, server.WithRepositoryResolver(func(ctx context.Context, repository string) (server.RepositoryIdentity, error) {
		if repository == "slow/one" {
			close(started)
			select {
			case <-release:
			case <-ctx.Done():
				return server.RepositoryIdentity{}, ctx.Err()
			}
		}
		return server.RepositoryIdentity{ID: 1, FullName: repository}, nil
	}))
	result := make(chan int, 1)
	go func() { result <- request(handler, "POST", path, f.admin, "old", "", `{"repository":"slow/one"}`).Code }()
	select {
	case <-started:
	case code := <-result:
		t.Fatalf("slow verification was refused before provider: %d", code)
	case <-time.After(5 * time.Second):
		t.Fatal("slow verification did not reach provider")
	}
	require(t, request(handler, "POST", path, f.admin, "new", "", `{"repository":"new/one"}`), 200)
	release <- struct{}{}
	select {
	case code := <-result:
		if code != http.StatusConflict {
			t.Fatalf("stale concurrent response: %d", code)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("stale verification did not return")
	}
	if got := require(t, request(handler, "GET", "/api/v1/projects/"+project, f.admin, "", "", ""), 200); got["repository"] != "new/one" {
		t.Fatal(got)
	}
}

func TestProjectRepositoryTransferManagerAuthorityAtReceiptAndCommit(t *testing.T) {
	f := setup(t)
	project := f.project(t, "owner/one")
	const manager = "manager-token-0123456789abcdef01234567"
	digest := sha256.Sum256([]byte(manager))
	grant := func(id, key string) string {
		return require(t, request(f.handler, "POST", "/api/v1/projects/"+id+"/credentials", f.admin, key, "", `{"token_sha256":"`+hex.EncodeToString(digest[:])+`","permissions":["manage"]}`), 200)["id"].(string)
	}
	id := grant(project, "manager")
	// Leave a personal manager so the concurrent downgrade can succeed.
	projectManagerGrant(t, f, project, "synthetic-remaining-manager-token")

	path := "/api/v1/projects/" + project + "/repository"
	body := `{"repository":"neworg/one"}`
	require(t, request(f.handler, "POST", path, manager, "rename", "", body), 200)
	revoke := func() {
		require(t, request(f.handler, "PUT", "/api/v1/projects/"+project+"/credentials/"+id, f.admin, "downgrade", "", `{"expected_permissions":["read","write","manage"],"permissions":["read"]}`), 200)
	}
	handler := server.New(f.store, server.WithRepositoryResolver(func(_ context.Context, repository string) (server.RepositoryIdentity, error) {
		revoke()
		return server.RepositoryIdentity{ID: 1, FullName: repository}, nil
	}))
	require(t, request(handler, "POST", path, manager, "race", "", `{"repository":"another/one"}`), 403)
	prior := f.calls.Load()
	require(t, request(f.handler, "POST", path, manager, "rename", "", body), 403)
	if f.calls.Load() != prior {
		t.Fatal("revoked manager reached provider")
	}
	if got := require(t, request(f.handler, "GET", "/api/v1/projects/"+project, f.admin, "", "", ""), 200); got["repository"] != "neworg/one" {
		t.Fatal(got)
	}
}
