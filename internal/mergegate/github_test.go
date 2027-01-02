package mergegate

import (
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net/http"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"
)

const (
	githubTestToken = "fixture-installation-token"
	githubTestSHA   = "1575d50c1398d00917cbddf4020f0c52c40e4ed0"
	githubTestPath  = "/repos/owner/repo"
	githubTestMint  = "/app/installations/82/access_tokens"
)

var githubTestActor = statusCreator{ID: 83, Login: "controller-gate[bot]", Type: "Bot"}

var githubTestTime = time.Date(2026, time.December, 3, 1, 0, 0, 0, time.UTC)

func TestGitHubStatusDescriptionSafelyTruncates(t *testing.T) {
	const prefix = "Held: PR #1 — "
	long := prefix + strings.Repeat("界", 100)
	payload := githubStatusPayload("owner/repo", Check{Summary: long})
	got := payload.Description
	if len(got) > 140 || !utf8.ValidString(got) || !strings.HasPrefix(got, prefix) ||
		!strings.HasPrefix(long, strings.TrimSuffix(got, "…")) || !strings.HasSuffix(got, "…") {
		t.Fatalf("invalid truncated description (%d bytes): %q", len(got), got)
	}
}

var githubTestKey = sync.OnceValues(func() (*rsa.PrivateKey, error) {
	return rsa.GenerateKey(rand.Reader, 2048)
})

type githubTestTransport func(*http.Request) (*http.Response, error)

func (f githubTestTransport) RoundTrip(request *http.Request) (*http.Response, error) {
	return f(request)
}

type githubTestFixture struct {
	app     *GitHubApp
	now     time.Time
	mints   int
	handler githubTestTransport
}

func newGitHubTestFixture(t *testing.T, handler githubTestTransport) *githubTestFixture {
	t.Helper()
	key, err := githubTestKey()
	if err != nil {
		t.Fatal(err)
	}
	fixture := &githubTestFixture{now: githubTestTime, handler: handler}
	transport := githubTestTransport(func(request *http.Request) (*http.Response, error) {
		if request.URL.Scheme != "https" || request.URL.Host != "api.github.com" || request.URL.User != nil {
			t.Fatalf("unexpected GitHub destination %s", request.URL)
		}
		if request.Header.Get("Accept") != "application/vnd.github+json" || request.Header.Get("X-GitHub-Api-Version") == "" {
			t.Fatal("GitHub API headers missing")
		}
		if request.URL.Path == "/app" {
			if request.Method != http.MethodGet {
				t.Fatal("expected read of authenticated app")
			}
			assertGitHubTestJWT(t, request.Header.Get("Authorization"), &key.PublicKey, fixture.now)
			return githubTestResponse(t, http.StatusOK, map[string]any{"id": 81, "slug": "controller-gate"}), nil
		}
		if request.URL.Path != githubTestMint {
			if request.Header.Get("Authorization") != "Bearer "+githubTestToken {
				t.Fatal("expected installation token")
			}
			if request.URL.Path == "/users/"+githubTestActor.Login {
				if request.Method != http.MethodGet || request.URL.EscapedPath() != "/users/controller-gate%5Bbot%5D" {
					t.Fatal("expected escaped read of app's bot account")
				}
				return githubTestResponse(t, http.StatusOK, githubTestActor), nil
			}
			return fixture.handler(request)
		}
		fixture.mints++
		if request.Method != http.MethodPost {
			t.Fatalf("wrong installation token method %s", request.Method)
		}
		assertGitHubTestJWT(t, request.Header.Get("Authorization"), &key.PublicKey, fixture.now)
		var scope map[string]any
		readGitHubTestRequest(t, request, &scope)
		want := map[string]any{
			"permissions":  map[string]any{"statuses": "write"},
			"repositories": []any{"repo"},
		}
		if !reflect.DeepEqual(scope, want) {
			t.Fatalf("installation token scope = %v", scope)
		}
		return githubTestResponse(t, http.StatusCreated, installationCredential{
			Token: githubTestToken, ExpiresAt: fixture.now.Add(time.Hour),
		}), nil
	})
	keyPEM := pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)})
	fixture.app, err = NewGitHubApp(81, map[string]int64{"Owner/Repo": 82}, keyPEM, &http.Client{Transport: transport})
	if err != nil {
		t.Fatal(err)
	}
	fixture.app.now = func() time.Time { return fixture.now }
	return fixture
}

func assertGitHubTestJWT(t *testing.T, header string, key *rsa.PublicKey, now time.Time) {
	t.Helper()
	jwt, ok := strings.CutPrefix(header, "Bearer ")
	parts := strings.Split(jwt, ".")
	if !ok || len(parts) != 3 {
		t.Fatal("missing GitHub App JWT")
	}
	decode := base64.RawURLEncoding.DecodeString
	algorithm, err := decode(parts[0])
	if err != nil || string(algorithm) != `{"alg":"RS256","typ":"JWT"}` {
		t.Fatal("bad JWT header")
	}
	claims, err := decode(parts[1])
	if err != nil {
		t.Fatal("JWT claims are not base64url")
	}
	var extracted struct {
		IssuedAt  int64  `json:"iat"`
		ExpiresAt int64  `json:"exp"`
		Issuer    string `json:"iss"`
	}
	if err := json.Unmarshal(claims, &extracted); err != nil || extracted.Issuer != "81" ||
		extracted.IssuedAt != now.Add(-time.Minute).Unix() || extracted.ExpiresAt != now.Add(9*time.Minute).Unix() {
		t.Fatal("unexpected GitHub App JWT claims")
	}
	signature, err := decode(parts[2])
	digest := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
	if err != nil || rsa.VerifyPKCS1v15(key, crypto.SHA256, digest[:], signature) != nil {
		t.Fatal("JWT signature did not verify")
	}
}

func githubTestResponse(t *testing.T, status int, data any) *http.Response {
	t.Helper()
	encoded, err := json.Marshal(data)
	if err != nil {
		t.Fatal(err)
	}
	return &http.Response{StatusCode: status, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(string(encoded)))}
}

func readGitHubTestRequest(t *testing.T, request *http.Request, out any) {
	t.Helper()
	defer request.Body.Close()
	if err := json.NewDecoder(request.Body).Decode(out); err != nil {
		t.Fatal(err)
	}
}

func githubTestStatus(check Check) githubStatus {
	return githubStatus{statusPayload: githubStatusPayload("owner/repo", check), ID: 129, Creator: githubTestActor}
}

func githubTestInventory(t *testing.T, statuses ...githubStatus) *http.Response {
	t.Helper()
	if statuses == nil {
		statuses = []githubStatus{}
	}
	return githubTestResponse(t, http.StatusOK, statuses)
}

func assertGitHubTestList(t *testing.T, request *http.Request, sha string) {
	t.Helper()
	query := request.URL.Query()
	if request.URL.Path != githubTestPath+"/commits/"+sha+"/statuses" ||
		query.Get("per_page") != "100" || query.Get("page") == "" {
		t.Fatalf("unsafe GitHub status selector %s", request.URL.RequestURI())
	}
}

func TestGitHubAppAppendsChangedStatusAndReusesIdenticalState(t *testing.T) {
	check := Check{SHA: githubTestSHA, ExternalID: "comparison-4", Summary: "Review in progress"}
	var history []githubStatus
	var calls []string
	fixture := newGitHubTestFixture(t, func(request *http.Request) (*http.Response, error) {
		calls = append(calls, request.Method)
		switch request.Method {
		case http.MethodGet:
			assertGitHubTestList(t, request, check.SHA)
			return githubTestInventory(t, history...), nil
		case http.MethodPost:
			var payload statusPayload
			readGitHubTestRequest(t, request, &payload)
			state := check.Conclusion
			if state == "" {
				state = "pending"
			}
			prefix := "https://github.com/owner/repo/commit/" + check.SHA + "#firecontroller-"
			if request.URL.Path != githubTestPath+"/statuses/"+check.SHA || payload.State != state ||
				payload.Context != CheckName || payload.Description != check.Summary ||
				!strings.HasPrefix(payload.TargetURL, prefix) || len(payload.TargetURL) != len(prefix)+64 ||
				strings.Contains(payload.TargetURL, check.ExternalID) {
				t.Fatalf("wrong status publication: %s %+v", request.URL.Path, payload)
			}
			if len(history) != 0 && payload.TargetURL != history[0].TargetURL {
				t.Fatal("status update changed the identity")
			}
			status := githubStatus{statusPayload: payload, ID: int64(len(history) + 1), Creator: githubTestActor}
			history = append([]githubStatus{status}, history...)
			return githubTestResponse(t, http.StatusCreated, status), nil
		default:
			t.Fatalf("unexpected GitHub method %s", request.Method)
			return nil, nil
		}
	})
	ctx := context.Background()
	if err := fixture.app.Publish(ctx, "Owner/Repo", check); err != nil {
		t.Fatal(err)
	}
	check.Conclusion, check.Summary = "success", "Reviewed"
	if err := fixture.app.Publish(ctx, "owner/repo", check); err != nil {
		t.Fatal(err)
	}
	check.Conclusion, check.Summary, check.OnlyExisting = "failure", "Review no longer eligible", true
	if err := fixture.app.Publish(ctx, "owner/repo", check); err != nil {
		t.Fatal(err)
	}
	if err := fixture.app.Publish(ctx, "owner/repo", check); err != nil {
		t.Fatal(err)
	}
	if fixture.mints != 1 {
		t.Fatalf("published with %d token mints", fixture.mints)
	}
	fixture.now = fixture.now.Add(59 * time.Minute)
	if err := fixture.app.Publish(ctx, "owner/repo", check); err != nil {
		t.Fatal(err)
	}
	if want := []string{"GET", "POST", "GET", "POST", "GET", "POST", "GET", "GET"}; !reflect.DeepEqual(calls, want) || fixture.mints != 2 {
		t.Fatalf("unexpected API sequence %v with %d token mints", calls, fixture.mints)
	}
}

func TestGitHubAppOnlyExistingAndConflictingIdentity(t *testing.T) {
	check := Check{SHA: githubTestSHA, ExternalID: "comparison-5", Conclusion: "failure", Summary: "Superseded", OnlyExisting: true}
	for _, fixture := range []struct {
		name    string
		handler func(*testing.T) *http.Response
		wantErr bool
	}{
		{name: "absent", handler: func(t *testing.T) *http.Response { return githubTestInventory(t) }},
		{name: "different claim", wantErr: true, handler: func(t *testing.T) *http.Response {
			otherCheck := check
			otherCheck.ExternalID = "comparison-6"
			return githubTestInventory(t, githubTestStatus(otherCheck))
		}},
		{name: "different bot", wantErr: true, handler: func(t *testing.T) *http.Response {
			status := githubTestStatus(check)
			status.Creator.ID++
			return githubTestInventory(t, status, githubTestStatus(check))
		}},
		{name: "context capitalization conflict", wantErr: true, handler: func(t *testing.T) *http.Response {
			status := githubTestStatus(check)
			status.Context = strings.ToLower(status.Context)
			return githubTestInventory(t, status)
		}},
		{name: "invalid list", wantErr: true, handler: func(t *testing.T) *http.Response {
			return githubTestResponse(t, http.StatusOK, nil)
		}},
		{name: "invalid current status", wantErr: true, handler: func(t *testing.T) *http.Response {
			status := githubTestStatus(check)
			status.State = "neutral"
			return githubTestInventory(t, status)
		}},
	} {
		t.Run(fixture.name, func(t *testing.T) {
			client := newGitHubTestFixture(t, func(request *http.Request) (*http.Response, error) {
				if request.Method != http.MethodGet {
					t.Fatalf("sent write on %s inventory", fixture.name)
				}
				return fixture.handler(t), nil
			})
			err := client.app.Publish(context.Background(), "owner/repo", check)
			if gotErr := err != nil; gotErr != fixture.wantErr {
				t.Fatalf("Publish produced %v, wantErr %v", err, fixture.wantErr)
			}
		})
	}
}

func TestGitHubAppMovesItsMarkedComparisonToTheSharedClaim(t *testing.T) {
	const repo = "owner/repo"
	check := comparisonCheck(5, githubTestSHA)
	previous := check
	previous.ExternalID = "fc-merge-v1:5:177:" + githubTestSHA
	current := githubTestStatus(previous)
	writes := 0
	client := newGitHubTestFixture(t, func(request *http.Request) (*http.Response, error) {
		if request.Method == http.MethodGet {
			return githubTestInventory(t, current), nil
		}
		writes++
		var got statusPayload
		if err := json.NewDecoder(request.Body).Decode(&got); err != nil || got != githubStatusPayload(repo, check) {
			t.Fatalf("unexpected status write: %+v, %v", got, err)
		}
		current = githubTestStatus(check)
		return githubTestResponse(t, http.StatusCreated, current), nil
	})
	for range 2 {
		if err := client.app.Publish(t.Context(), repo, check); err != nil {
			t.Fatal(err)
		}
	}
	if writes != 1 {
		t.Fatalf("claim transfer wrote %d times", writes)
	}
	current.TargetURL = strings.Replace(current.TargetURL, githubTestSHA, strings.Repeat("7", 40), 1)
	if err := client.app.Publish(t.Context(), repo, check); err == nil || writes != 1 {
		t.Fatalf("foreign commit marker was treated as owned: %v, writes %d", err, writes)
	}
}

func TestGitHubAppLostStatusNeverRepostsOrOvertakes(t *testing.T) {
	check := Check{SHA: githubTestSHA, ExternalID: "comparison-5", Conclusion: "success", Summary: "Reviewed"}
	visible := false
	writes := 0
	client := newGitHubTestFixture(t, func(request *http.Request) (*http.Response, error) {
		if request.Method == http.MethodGet {
			if !visible {
				return githubTestInventory(t), nil
			}
			return githubTestInventory(t, githubTestStatus(check)), nil
		}
		writes++
		return nil, errors.New("test transport may contain sensitive diagnostics")
	})
	newState := check
	newState.Conclusion = "failure"
	for _, desired := range []Check{check, check, newState} {
		err := client.app.Publish(context.Background(), "owner/repo", desired)
		if err == nil || !strings.Contains(err.Error(), "unconfirmed") || strings.Contains(err.Error(), "sensitive") {
			t.Fatalf("wrong ambiguous outcome: %v", err)
		}
	}
	visible = true
	if err := client.app.Publish(context.Background(), "owner/repo", check); err != nil {
		t.Fatal(err)
	}
	if writes != 1 {
		t.Fatalf("sent %d writes for an unconfirmed publication", writes)
	}
}

func TestGitHubAppRequiresVerifiedStatusResponse(t *testing.T) {
	check := Check{SHA: githubTestSHA, ExternalID: "comparison-5", Conclusion: "failure", Summary: "Review no longer eligible"}
	var writes int
	client := newGitHubTestFixture(t, func(request *http.Request) (*http.Response, error) {
		status := githubTestStatus(check)
		status.State = "success"
		if request.Method == http.MethodGet {
			return githubTestInventory(t, status), nil
		}
		writes++
		return githubTestResponse(t, http.StatusCreated, status), nil
	})
	for range 2 {
		if err := client.app.Publish(context.Background(), "owner/repo", check); err == nil {
			t.Fatal("accepted a successful HTTP response that left the status passing")
		}
	}
	if writes != 2 {
		t.Fatalf("sent %d writes for an unverified publication", writes)
	}
}

func TestGitHubAppCanRetryUnconfirmedRevocation(t *testing.T) {
	check := Check{SHA: githubTestSHA, ExternalID: "comparison-5", Conclusion: "failure", Summary: "Held after review changed", OnlyExisting: true}
	old := check
	old.Conclusion, old.Summary = "success", "Previously approved"
	current := githubTestStatus(old)
	var writes int
	client := newGitHubTestFixture(t, func(request *http.Request) (*http.Response, error) {
		if request.Method == http.MethodGet {
			return githubTestInventory(t, current), nil
		}
		writes++
		if writes == 1 {
			return githubTestResponse(t, http.StatusBadGateway, nil), nil
		}
		current = githubTestStatus(check)
		return githubTestResponse(t, http.StatusCreated, current), nil
	})
	if err := client.app.Publish(t.Context(), "owner/repo", check); err == nil {
		t.Fatal("accepted an unproved revocation")
	}
	if err := client.app.Publish(t.Context(), "owner/repo", check); err != nil {
		t.Fatal(err)
	}
	if writes != 2 || current.State != "failure" {
		t.Fatalf("retry left the old approval: writes=%d state=%s", writes, current.State)
	}
}

func TestGitHubAppRevokedComparisonCanSupplyHeadFallback(t *testing.T) {
	for _, conclusion := range []string{"", "failure"} {
		check := Check{SHA: githubTestSHA, ExternalID: "comparison-5", Conclusion: conclusion, Summary: "Revoked"}
		client := newGitHubTestFixture(t, func(request *http.Request) (*http.Response, error) {
			if request.Method != http.MethodGet {
				t.Fatal("attempted to overwrite the revoked comparison")
			}
			return githubTestInventory(t, githubTestStatus(check)), nil
		})
		if err := client.app.Publish(t.Context(), "owner/repo", headCheck(5, githubTestSHA)); err != nil {
			t.Fatal(err)
		}
	}
}

func TestGitHubAppStatusReadFollowsBoundedPages(t *testing.T) {
	check := Check{SHA: githubTestSHA, ExternalID: "comparison-5", Conclusion: "success", Summary: "Reviewed"}
	seen := 0
	client := newGitHubTestFixture(t, func(request *http.Request) (*http.Response, error) {
		if request.Method != http.MethodGet {
			t.Fatal("wrote to incomplete status inventory")
		}
		assertGitHubTestList(t, request, check.SHA)
		seen++
		if request.URL.Query().Get("page") == "1" {
			unrelated := githubTestStatus(check)
			unrelated.Context = "other status"
			unrelated.ID++
			response := githubTestInventory(t, unrelated)
			response.Header.Set("Link", `<https://example.invalid/statuses?page=2>; rel="next"`)
			return response, nil
		}
		return githubTestInventory(t, githubTestStatus(check)), nil
	})
	if err := client.app.Publish(context.Background(), "owner/repo", check); err != nil || seen != 2 {
		t.Fatalf("page-two ownership produced err %v after %d reads", err, seen)
	}
}

func TestGitHubAppValidatesSelectorsAndRefusesRedirects(t *testing.T) {
	check := Check{SHA: githubTestSHA, ExternalID: "comparison-5", Conclusion: "success", Summary: "Reviewed"}
	client := newGitHubTestFixture(t, func(request *http.Request) (*http.Response, error) {
		if request.Method != http.MethodGet {
			t.Fatalf("redirected a write")
		}
		response := githubTestResponse(t, http.StatusTemporaryRedirect, nil)
		response.Header.Set("Location", "https://example.invalid/capture")
		return response, nil
	})
	for _, repo := range []string{"owner/..", "owner/repo?path=", "owner/repo%2fother", "a/b/c", "owner/K"} {
		if err := client.app.Publish(context.Background(), repo, check); err == nil {
			t.Fatalf("accepted repository selector %q", repo)
		}
	}
	badSHA := check
	badSHA.SHA = strings.Repeat("a", 39) + "/"
	if err := client.app.Publish(context.Background(), "owner/repo", badSHA); err == nil || client.mints != 0 {
		t.Fatalf("bad SHA resulted in err %v and %d token mints", err, client.mints)
	}
	if err := client.app.Publish(context.Background(), "owner/repo", check); err == nil || !strings.Contains(err.Error(), "307") {
		t.Fatalf("GitHub redirect result = %v", err)
	}
}

// The App can be public, so other accounts may install it. Tokens are only
// minted for configured repository/installation pairs, and an unconfigured
// repository is refused before any request.
func TestGitHubAppUsesEachRepositorysOwnInstallationOnly(t *testing.T) {
	key, err := githubTestKey()
	if err != nil {
		t.Fatal(err)
	}
	var mints []string
	transport := githubTestTransport(func(request *http.Request) (*http.Response, error) {
		switch {
		case strings.HasPrefix(request.URL.Path, "/app/installations/"):
			var scope struct {
				Repositories []string `json:"repositories"`
			}
			readGitHubTestRequest(t, request, &scope)
			mints = append(mints, request.URL.Path+" "+strings.Join(scope.Repositories, ","))
			return githubTestResponse(t, http.StatusCreated, installationCredential{Token: githubTestToken, ExpiresAt: githubTestTime.Add(time.Hour)}), nil
		case request.URL.Path == "/app":
			return githubTestResponse(t, http.StatusOK, map[string]any{"id": 81, "slug": "controller-gate"}), nil
		case request.URL.Path == "/users/"+githubTestActor.Login:
			return githubTestResponse(t, http.StatusOK, githubTestActor), nil
		case strings.HasSuffix(request.URL.Path, "/statuses"):
			return githubTestInventory(t), nil
		}
		t.Fatalf("unexpected request %s %s", request.Method, request.URL.Path)
		return nil, nil
	})
	keyPEM := pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)})
	app, err := NewGitHubApp(81, map[string]int64{"org/controller": 82, "person/game": 91}, keyPEM, &http.Client{Transport: transport})
	if err != nil {
		t.Fatal(err)
	}
	app.now = func() time.Time { return githubTestTime }
	check := Check{SHA: githubTestSHA, ExternalID: "comparison-1", Summary: "Waiting", OnlyExisting: true}
	for _, repo := range []string{"org/controller", "Person/Game"} {
		if err := app.Publish(context.Background(), repo, check); err != nil {
			t.Fatalf("publish %s: %v", repo, err)
		}
	}
	want := []string{"/app/installations/82/access_tokens controller", "/app/installations/91/access_tokens game"}
	if !reflect.DeepEqual(mints, want) {
		t.Fatalf("installation tokens = %v, want %v", mints, want)
	}
	if err := app.Publish(context.Background(), "stranger/repo", check); err == nil || len(mints) != 2 {
		t.Fatalf("unconfigured repository: err=%v mints=%v", err, mints)
	}
	for _, bad := range []map[string]int64{nil, {"org/controller": 0}, {"not-a-repo": 82}} {
		if _, err := NewGitHubApp(81, bad, keyPEM, nil); err == nil {
			t.Fatalf("accepted installations %v", bad)
		}
	}
}

// A success that GitHub never stored must not hold the project for good. Until
// it is too late for that write to land, nothing may be posted over it.
func TestGitHubAppRecoversFromASuccessThatNeverLanded(t *testing.T) {
	pending := Check{SHA: githubTestSHA, ExternalID: "comparison-5", Summary: "Waiting"}
	success := pending
	success.Conclusion, success.Summary = "success", "Reviewed"
	current, lost, writes := githubTestStatus(pending), true, 0
	client := newGitHubTestFixture(t, func(request *http.Request) (*http.Response, error) {
		if request.Method == http.MethodGet {
			return githubTestInventory(t, current), nil
		}
		writes++
		if lost {
			return nil, errors.New("connection lost")
		}
		var posted statusPayload
		readGitHubTestRequest(t, request, &posted)
		current = githubStatus{statusPayload: posted, ID: 130, Creator: githubTestActor}
		return githubTestResponse(t, http.StatusCreated, current), nil
	})
	revoked := pending
	revoked.Summary, revoked.OnlyExisting = "Withdrawn", true
	if client.app.Publish(t.Context(), "owner/repo", success) == nil {
		t.Fatal("accepted a lost success")
	}
	lost = false
	client.now = client.now.Add(unknownWriteLimit - time.Second)
	if client.app.Publish(t.Context(), "owner/repo", revoked) == nil || writes != 1 {
		t.Fatal("posted over a success that could still land", writes)
	}
	client.now = client.now.Add(time.Second)
	if err := client.app.Publish(t.Context(), "owner/repo", revoked); err != nil || current.Description != "Withdrawn" {
		t.Fatal("the lost success still blocks its revocation", err, current)
	}
	if err := client.app.Publish(t.Context(), "owner/repo", success); err != nil || current.State != "success" {
		t.Fatal("the lost success still blocks approval", err, current)
	}
}

// A success sent just before a restart can land after the next process's first
// pass, so a journaled approval GitHub does not show yet keeps its wait.
func TestGitHubAppKeepsWaitingForALostSuccessAfterARestart(t *testing.T) {
	gate, err := NewReconciler(filepath.Join(t.TempDir(), "gate.json"), 1)
	if err != nil {
		t.Fatal(err)
	}
	success := comparisonCheck(1, githubTestSHA)
	success.Conclusion = "success"
	if err := gate.remember(success, strings.Repeat("a", 64)); err != nil {
		t.Fatal(err)
	}
	held := comparisonCheck(1, githubTestSHA)
	held.Summary = "Held"
	current, writes := githubTestStatus(comparisonCheck(1, githubTestSHA)), 0
	client := newGitHubTestFixture(t, func(request *http.Request) (*http.Response, error) {
		if request.Method == http.MethodGet {
			return githubTestInventory(t, current), nil
		}
		writes++
		var posted statusPayload
		readGitHubTestRequest(t, request, &posted)
		current = githubStatus{statusPayload: posted, ID: 130, Creator: githubTestActor}
		return githubTestResponse(t, http.StatusCreated, current), nil
	})
	client.app.Recover("Owner/Repo", gate)
	if err := client.app.Publish(t.Context(), "owner/repo", held); err == nil || writes != 0 {
		t.Fatal("posted a hold that the lost success could still replace", err, writes)
	}
	landed := githubTestStatus(success)
	landed.ID, current = 120, landed
	if err := client.app.Publish(t.Context(), "owner/repo", held); err != nil || current.State != "pending" {
		t.Fatal("a success GitHub shows was not taken back", err, current)
	}

	// One that never landed stops blocking after the same limit.
	current, writes = githubTestStatus(comparisonCheck(1, githubTestSHA)), 0
	client.app.Recover("owner/repo", gate)
	client.now = client.now.Add(unknownWriteLimit)
	if err := client.app.Publish(t.Context(), "owner/repo", held); err != nil || writes != 1 {
		t.Fatal("the wait outlived its limit", err, writes)
	}
}

// Until a lost success can no longer land, nothing else on its commit proves
// that it's gone, and the journal must keep the approval.
func TestGitHubAppKeepsALostSuccessUntilItCannotLand(t *testing.T) {
	head := headCheck(5, githubTestSHA)
	head.OnlyExisting, head.Conclusion, head.Summary = false, "success", "Approved again"
	earlier := head
	earlier.Summary = "Approved"
	foreign := githubTestStatus(head)
	foreign.Creator = statusCreator{ID: 9, Login: "someone", Type: "User"}
	for _, test := range []struct {
		name, left string
		shown      githubStatus
	}{
		{"an earlier approval", "pending", githubTestStatus(earlier)},
		{"the comparison's old hold", "pending", githubTestStatus(Check{SHA: githubTestSHA, ExternalID: "comparison-5", Summary: "Waiting"})},
		{"another account's status", "success", foreign},
	} {
		for _, restarted := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s, restarted %t", test.name, restarted), func(t *testing.T) {
				current, lose := githubTestStatus(headCheck(5, githubTestSHA)), true
				client := newGitHubTestFixture(t, func(request *http.Request) (*http.Response, error) {
					if request.Method == http.MethodGet {
						return githubTestInventory(t, current), nil
					}
					if lose {
						return nil, errors.New("connection lost")
					}
					var posted statusPayload
					readGitHubTestRequest(t, request, &posted)
					current = githubStatus{statusPayload: posted, ID: current.ID + 1, Creator: githubTestActor}
					return githubTestResponse(t, http.StatusCreated, current), nil
				})
				path := filepath.Join(t.TempDir(), "gate.json")
				gate, err := NewReconciler(path, 5)
				if err != nil {
					t.Fatal(err)
				}
				for _, check := range []Check{earlier, head} {
					if err := gate.remember(check, strings.Repeat("a", 64)); err != nil {
						t.Fatal(err)
					}
				}
				if client.app.Publish(t.Context(), "owner/repo", head) == nil {
					t.Fatal("accepted a lost success")
				}
				if restarted {
					if gate, err = NewReconciler(path, 5); err != nil {
						t.Fatal(err)
					}
					client.app.unknownWrites = make(map[string]unknownWrite)
					client.app.Recover("Owner/Repo", gate)
				}
				current, lose = test.shown, false
				for range 2 {
					if gate.Revoke(t.Context(), client.app, "owner/repo") == nil || len(gate.ledger) != 1 {
						t.Fatal("forgot a success that can still land")
					}
				}
				if current.State != test.left {
					t.Fatalf("GitHub was left at %s, want %s", current.State, test.left)
				}
				// It lands after all.
				current = githubTestStatus(head)
				if err := gate.Revoke(t.Context(), client.app, "owner/repo"); err != nil || current.State != "pending" || len(gate.ledger) != 0 {
					t.Fatal("the late success was not taken back", err, current)
				}
			})
		}
	}
}

func TestGitHubAppLostHoldsLeaveRoomForRevocations(t *testing.T) {
	check := Check{SHA: githubTestSHA, ExternalID: "comparison-5", Conclusion: "success", Summary: "Approved"}
	current := githubTestStatus(check)
	client := newGitHubTestFixture(t, func(request *http.Request) (*http.Response, error) {
		if request.Method == http.MethodGet {
			return githubTestInventory(t, current), nil
		}
		var posted statusPayload
		readGitHubTestRequest(t, request, &posted)
		current = githubStatus{statusPayload: posted, ID: 130, Creator: githubTestActor}
		return githubTestResponse(t, http.StatusCreated, current), nil
	})
	fill := func(state string) {
		for i := range maxUnknownWrites {
			client.app.unknownWrites[fmt.Sprintf("owner/repo/%d", i)] = unknownWrite{statusPayload{State: state}, client.now}
		}
	}
	check.Conclusion, check.OnlyExisting = "", true
	fill("success")
	if client.app.Publish(t.Context(), "owner/repo", check) == nil || len(client.app.unknownWrites) != maxUnknownWrites {
		t.Fatal("forgot unconfirmed approvals")
	}
	fill("pending")
	if err := client.app.Publish(t.Context(), "owner/repo", check); err != nil || current.State != "pending" {
		t.Fatal("lost holds on old commits blocked a revocation", err)
	}
	current = githubTestStatus(Check{SHA: githubTestSHA, ExternalID: "comparison-5", Conclusion: "success", Summary: "Approved"})
	fill("success")
	client.now = client.now.Add(unknownWriteLimit)
	if err := client.app.Publish(t.Context(), "owner/repo", check); err != nil || current.State != "pending" {
		t.Fatal("approvals that can no longer land blocked a revocation", err)
	}
}

// A commit that was once a test merge can become a PR's head. Approving it
// moves the claim while the status still blocks.
func TestGitHubAppApprovesAHeadThatWasAComparison(t *testing.T) {
	current := githubTestStatus(Check{SHA: githubTestSHA, ExternalID: "comparison-5", Summary: "Revoked"})
	client := newGitHubTestFixture(t, func(request *http.Request) (*http.Response, error) {
		if request.Method == http.MethodGet {
			return githubTestInventory(t, current), nil
		}
		var posted statusPayload
		readGitHubTestRequest(t, request, &posted)
		current = githubStatus{statusPayload: posted, ID: current.ID + 1, Creator: githubTestActor}
		return githubTestResponse(t, http.StatusCreated, current), nil
	})
	head := headCheck(5, githubTestSHA)
	head.OnlyExisting = false
	for _, conclusion := range []string{"", "success"} {
		head.Conclusion = conclusion
		if err := client.app.Publish(t.Context(), "owner/repo", head); err != nil {
			t.Fatalf("%q: %v", conclusion, err)
		}
	}
	if current.State != "success" {
		t.Fatalf("head left at %s", current.State)
	}
}

func TestGitHubAppReportsAnotherAccountsStatus(t *testing.T) {
	check := Check{SHA: githubTestSHA, ExternalID: "comparison-5", Summary: "Waiting", OnlyExisting: true}
	foreign := githubTestStatus(check)
	foreign.Creator.ID++
	client := newGitHubTestFixture(t, func(request *http.Request) (*http.Response, error) {
		if request.Method != http.MethodGet {
			t.Fatal("wrote over another account's status")
		}
		return githubTestInventory(t, foreign), nil
	})
	if err := client.app.Publish(t.Context(), "owner/repo", check); !errors.Is(err, errForeignStatus) {
		t.Fatal(err)
	}
}

func TestGitHubAppWaitsAsLongAsARateLimitAsks(t *testing.T) {
	check := Check{SHA: githubTestSHA, ExternalID: "comparison-4", Summary: "Review in progress"}
	calls, limited := 0, true
	fixture := newGitHubTestFixture(t, func(request *http.Request) (*http.Response, error) {
		calls++
		if limited {
			response := githubTestResponse(t, http.StatusTooManyRequests, map[string]any{})
			response.Header.Set("Retry-After", "120")
			return response, nil
		}
		return githubTestInventory(t, githubTestStatus(check)), nil
	})
	if err := fixture.app.Publish(t.Context(), "owner/repo", check); err == nil || calls != 1 {
		t.Fatal("a rate-limited read did not fail once", calls, err)
	}
	limited = false
	fixture.now = fixture.now.Add(119 * time.Second)
	if err := fixture.app.Publish(t.Context(), "Owner/Repo", check); err == nil || calls != 1 {
		t.Fatal("the gate asked again before the limit ended", calls, err)
	}
	fixture.now = fixture.now.Add(time.Second)
	if err := fixture.app.Publish(t.Context(), "owner/repo", check); err != nil || calls != 2 {
		t.Fatal("the gate did not go on after the limit", calls, err)
	}
}

func TestGitHubAppRetainsExactProviderRetryFloor(t *testing.T) {
	for _, tc := range []struct {
		name    string
		status  int
		headers http.Header
		wait    time.Duration
	}{
		{"long-retry", http.StatusTooManyRequests, http.Header{"Retry-After": {"7200"}}, 2 * time.Hour},
		{"later-primary-reset", http.StatusTooManyRequests, http.Header{"Retry-After": {"1"}, "X-Ratelimit-Remaining": {"0"}, "X-Ratelimit-Reset": {fmt.Sprint(githubTestTime.Add(90 * time.Second).Unix())}}, 95 * time.Second},
		{"http-date", http.StatusTooManyRequests, http.Header{"Retry-After": {githubTestTime.Add(90 * time.Second).UTC().Format(http.TimeFormat)}}, 90 * time.Second},
		{"no-timing", http.StatusTooManyRequests, http.Header{}, time.Minute},
		{"ordinary-forbidden", http.StatusForbidden, http.Header{}, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			check := Check{SHA: githubTestSHA, ExternalID: "comparison-4", Summary: "Review in progress"}
			calls := 0
			f := newGitHubTestFixture(t, func(request *http.Request) (*http.Response, error) {
				calls++
				if calls == 1 {
					response := githubTestResponse(t, tc.status, map[string]any{})
					response.Header = tc.headers.Clone()
					return response, nil
				}
				return githubTestInventory(t, githubTestStatus(check)), nil
			})
			if err := f.app.Publish(t.Context(), "owner/repo", check); err == nil || calls != 1 {
				t.Fatal("expected one refused request")
			}
			if tc.wait > 0 {
				f.now = f.now.Add(tc.wait - time.Nanosecond)
				if err := f.app.Publish(t.Context(), "owner/repo", check); err == nil || calls != 1 {
					t.Fatal("request admitted before the provider floor", calls, err)
				}
				f.now = f.now.Add(time.Nanosecond)
			}
			if err := f.app.Publish(t.Context(), "owner/repo", check); err != nil || calls != 2 {
				t.Fatal("request did not resume at the established floor", calls, err)
			}
		})
	}
}

func TestGitHubAppDoesNotShortenUnsupportedRetryFloor(t *testing.T) {
	check := Check{SHA: githubTestSHA, ExternalID: "comparison-4", Summary: "Review in progress"}
	calls := 0
	f := newGitHubTestFixture(t, func(request *http.Request) (*http.Response, error) {
		calls++
		response := githubTestResponse(t, http.StatusTooManyRequests, map[string]any{})
		response.Header.Set("Retry-After", "172800")
		return response, nil
	})
	if err := f.app.Publish(t.Context(), "owner/repo", check); err == nil || calls != 1 {
		t.Fatal("expected one refused request")
	}
	f.now = f.now.Add(25 * time.Hour)
	if err := f.app.Publish(t.Context(), "owner/repo", check); err == nil || calls != 1 || !strings.Contains(err.Error(), "unsupported provider retry timing") {
		t.Fatal("unsupported floor was shortened", calls, err)
	}
}
