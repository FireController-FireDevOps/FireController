package reviewexec

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/FireController-FireDevOps/FireController/internal/client"
	"github.com/FireController-FireDevOps/FireController/internal/mcpadapter"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestCheckpointPublicationMCPRecoversOnlyOnExplicitSameKeyRetry(t *testing.T) {
	f, _, evidence := checkpointFixture(t, 0)
	const worker = "checkpoint-mcp-fixture"
	const key = "fixture-checkpoint-receipt"
	admissionSQL(t, f, `INSERT INTO workers(project_id,id,name) VALUES(?,?,?)`, attemptProject, worker, "Synthetic checkpoint worker")
	revision := adjudicationRead(t, f, evidence).Revision
	publicationPath := "/api/v1/projects/" + attemptProject + "/reviews/publications"

	var posts atomic.Int64
	originals := make(chan client.ReviewRequestReceipt, 1)
	mux := http.NewServeMux()
	f.e.Register(mux)
	mux.HandleFunc("GET /api/v1/instance", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]string{"instance_id": f.store.InstanceID()})
	})
	service := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != publicationPath || posts.Add(1) != 1 {
			mux.ServeHTTP(w, r)
			return
		}
		committed := httptest.NewRecorder()
		mux.ServeHTTP(committed, r)
		var receipt client.ReviewRequestReceipt
		if committed.Code != http.StatusAccepted || json.Unmarshal(committed.Body.Bytes(), &receipt) != nil ||
			receipt.State != "queued" || !validPublicationID(receipt.ID) || receipt.Revision < 1 {
			t.Errorf("fixture did not commit an ordinary publication receipt: HTTP %d", committed.Code)
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		originals <- receipt
		// Lose only the first response body after the real local handler commits.
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Content-Length", strconv.Itoa(committed.Body.Len()))
		w.WriteHeader(committed.Code)
		_, _ = io.WriteString(w, "{")
	}))
	defer service.Close()

	dir := t.TempDir()
	credential := filepath.Join(dir, "fixture-token")
	if err := os.WriteFile(credential, []byte(f.writer+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	profilePath := filepath.Join(dir, "profiles.json")
	profile := map[string]any{"version": 1, "profiles": map[string]map[string]string{"fixture": {
		"server_url": service.URL, "instance_id": f.store.InstanceID(), "project_id": attemptProject,
		"worker_id": worker, "credential_file": credential,
	}}}
	raw, err := json.Marshal(profile)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(profilePath, raw, 0600); err != nil {
		t.Fatal(err)
	}
	server, err := mcpadapter.New([]string{"--profile", "fixture", "--profiles-file", profilePath}, nil)
	if err != nil {
		t.Fatal(err)
	}
	a, b := mcp.NewInMemoryTransports()
	serverSession, err := server.Connect(t.Context(), a, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer serverSession.Close()
	sdk := mcp.NewClient(&mcp.Implementation{Name: "checkpoint-mcp-fixture", Version: "1"}, nil)
	session, err := sdk.Connect(t.Context(), b, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer session.Close()

	args := &mcp.CallToolParams{Name: "review_checkpoint_publish", Arguments: map[string]any{
		"evidence_id": evidence, "idempotency_key": key, "expected_revision": revision, "wait_seconds": 0,
	}}
	call := func(dst any) bool {
		t.Helper()
		result, err := session.CallTool(t.Context(), args)
		if err != nil || result == nil {
			t.Fatalf("expected a typed tool result: %v", err)
		}
		raw, err := json.Marshal(result.StructuredContent)
		if err != nil || json.Unmarshal(raw, dst) != nil {
			t.Fatalf("could not decode typed tool result")
		}
		return result.IsError
	}
	var failure struct {
		Error mcpadapter.Diagnostic `json:"error"`
	}
	if !call(&failure) || failure.Error.Code != "invalid_response" || !failure.Error.OutcomeUnknown ||
		!strings.Contains(failure.Error.Action, "exact same idempotency key") || posts.Load() != 1 {
		t.Fatalf("lost response did not preserve explicit same-key recovery: diagnostic=%+v posts=%d", failure.Error, posts.Load())
	}
	var original client.ReviewRequestReceipt
	select {
	case original = <-originals:
	default:
		t.Fatal("fixture did not capture the committed response")
	}
	readCount := func() int {
		t.Helper()
		var count int
		if err := f.store.DB().QueryRowContext(t.Context(),
			`SELECT count(*) FROM review_checkpoint_publications WHERE evidence_id=?`, evidence).Scan(&count); err != nil {
			t.Fatal(err)
		}
		return count
	}
	if count := readCount(); count != 1 {
		t.Fatalf("publication was not durable before explicit retry: %d records", count)
	}
	before := checkpointSQLState(t, f)
	var replay client.ReviewRequestReceipt
	if call(&replay) || !reflect.DeepEqual(replay, original) || posts.Load() != 2 || readCount() != 1 ||
		checkpointSQLState(t, f) != before {
		t.Fatalf("same-key retry changed the publication or its receipt: posts=%d original=%+v replay=%+v", posts.Load(), original, replay)
	}
}
