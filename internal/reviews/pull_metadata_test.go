package reviews

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"reflect"
	"strings"
	"testing"
)

func metadataRead(t *testing.T, f *apiFixture, number int64, snapshot string) PullResponse {
	t.Helper()
	route := fmt.Sprintf("/pulls/%d", number)
	if snapshot != "" {
		route += "?snapshot=" + url.QueryEscape(snapshot)
	}
	var got PullResponse
	nativeRead(t, f, route, &got)
	return got
}
func TestPullMetadataHTTPUnknownZeroAndNativeHeadRetention(t *testing.T) {
	f := newAPIFixture(t)
	pull := nativePull(1)
	zero := false
	pull.Diff = &PullDiff{}
	pull.IsDraft = &zero
	pull.MergedAt = "2026-01-01T00:02:03.123456789Z"
	first := f.observe(t, reviewRequest(0, []PullInput{pull, nativePull(2)}), "metadata-initial")["id"].(string)
	saved := metadataRead(t, f, 1, first)
	if saved.Pull.Diff == nil || *saved.Pull.Diff != (PullDiff{}) || saved.Pull.IsDraft == nil || *saved.Pull.IsDraft || saved.Pull.MergedAt != pull.MergedAt {
		t.Fatal("known zero/false/time lost", saved.Pull)
	}
	unknown := metadataRead(t, f, 2, "")
	if unknown.Pull.Diff != nil || unknown.Pull.IsDraft != nil || unknown.Pull.MergedAt != "" {
		t.Fatal("unknown metadata fabricated")
	}
	body := nativeRead(t, f, "/pulls/1?snapshot="+url.QueryEscape(first), &PullResponse{})
	incoming := pull
	incoming.Diff = nil
	incoming.IsDraft = nil
	incoming.MergedAt = ""
	a := nativeAttempt("metadata-wait", "prepared")
	mustNativePublish(t, f, NativePublication{Pull: incoming, Attempt: &a})
	same := metadataRead(t, f, 1, "")
	if !reflect.DeepEqual(same.Pull.Diff, pull.Diff) || !reflect.DeepEqual(same.Pull.IsDraft, pull.IsDraft) || same.Pull.MergedAt != pull.MergedAt {
		t.Fatal("unrelated native attempt discarded known metadata")
	}
	incoming.HeadSHA = strings.Repeat("c", 40)
	incoming.State = "open"
	a = nativeAttempt("metadata-new-head", "prepared")
	a.HeadSHA = incoming.HeadSHA
	mustNativePublish(t, f, NativePublication{Pull: incoming, Attempt: &a})
	changed := metadataRead(t, f, 1, "")
	if changed.Pull.Diff != nil || changed.Pull.IsDraft != nil || changed.Pull.MergedAt != "" {
		t.Fatal("new head inherited old metadata")
	}
	incoming.Diff = &PullDiff{3, 5, 7}
	draft := true
	incoming.IsDraft = &draft
	a = nativeAttempt("metadata-fresh-head", "prepared")
	a.HeadSHA = incoming.HeadSHA
	mustNativePublish(t, f, NativePublication{Pull: incoming, Attempt: &a})
	fresh := metadataRead(t, f, 1, "")
	if !reflect.DeepEqual(fresh.Pull.Diff, incoming.Diff) || fresh.Pull.IsDraft == nil || !*fresh.Pull.IsDraft {
		t.Fatal("fresh same-head known facts lost")
	}
	if !reflect.DeepEqual(body, nativeRead(t, f, "/pulls/1?snapshot="+url.QueryEscape(first), &PullResponse{})) {
		t.Fatal("pinned metadata changed")
	}
	if err := EnsureSchema(t.Context(), f.store); err != nil {
		t.Fatal(err)
	}
	if got := metadataRead(t, f, 1, ""); !reflect.DeepEqual(got.Pull.Diff, incoming.Diff) {
		t.Fatal("startup lost metadata")
	}
	if err := ValidatePullMetadataHistory(t.Context(), f.store.DB()); err != nil {
		t.Fatal(err)
	}
}
func TestPullMetadataHTTPInvalidAndIsolation(t *testing.T) {
	f := newAPIFixture(t)
	p := nativePull(1)
	base := "/api/v1/projects/" + f.project + "/reviews/observations"
	cases := []map[string]any{{"diff": map[string]any{}}, {"diff": map[string]any{"files": 0, "additions": 0}}, {"diff": map[string]any{"files": 0, "additions": nil, "deletions": 0}}, {"diff": map[string]any{"files": -1, "additions": 0, "deletions": 0}}, {"diff": map[string]any{"files": 2147483648, "additions": 0, "deletions": 0}}, {"diff": map[string]any{"files": 1.5, "additions": 0, "deletions": 0}}, {"is_draft": "false"}, {"merged_at": "not-a-time"}, {"state": "open", "merged_at": "2026-01-01T00:00:00Z"}}
	raw, _ := json.Marshal(reviewRequest(0, []PullInput{p}))
	for i, change := range cases {
		var document map[string]any
		json.Unmarshal(raw, &document)
		item := document["queue"].([]any)[0].(map[string]any)
		for key, value := range change {
			item[key] = value
		}
		w := f.call("POST", base, f.admin, fmt.Sprint("bad-meta-", i), document)
		if w.Code != 400 {
			t.Fatalf("invalid case %d admitted: %d", i, w.Code)
		}
	}
	for _, table := range []string{"review_snapshots", "review_pull_versions", "events", "receipts"} {
		var count int
		f.store.DB().QueryRow("SELECT count(*) FROM " + table).Scan(&count)
		if count != 0 {
			t.Fatal("invalid input wrote", table, count)
		}
	}
	f.observe(t, reviewRequest(0, []PullInput{p}), "metadata-own")
	if _, err := f.store.DB().Exec(`INSERT INTO projects(id,name,github_repository_id,repository) VALUES('metadata-other','Other',702,'owner/other')`); err != nil {
		t.Fatal(err)
	}
	w := f.call(http.MethodGet, "/api/v1/projects/metadata-other/reviews/pulls/1", f.readToken, "", nil)
	if w.Code != 403 {
		t.Fatal("cross-project read admitted", w.Code)
	}
}
func TestPullMetadataQueueEditAndAdditivePreserve(t *testing.T) {
	f := newAPIFixture(t)
	p := nativePull(1)
	draft := false
	p.Diff = &PullDiff{2, 3, 4}
	p.IsDraft = &draft
	p.MergedAt = "2026-01-01T00:00:00Z"
	f.observe(t, reviewRequest(0, []PullInput{p}), "metadata-additive")
	omitted := p
	omitted.Diff = nil
	omitted.IsDraft = nil
	omitted.MergedAt = ""
	transferApplyFor(t, f, transferRequest(1, TransferGroup{Source: "added-producer", Pulls: []PullInput{omitted}}), "metadata-transfer")
	q := QueuePullInput{Number: p.Number, Title: p.Title, State: p.State, HeadSHA: p.HeadSHA, BaseSHA: p.BaseSHA, BaseRef: p.BaseRef, CIState: p.CIState, Mergeability: p.Mergeability}
	w := queueEditHTTP(f, queueEditRequest(2, []QueuePullInput{q}, nil), "metadata-queue-edit")
	if w.Code != 201 {
		t.Fatal(w.Code, w.Body.String())
	}
	kept := metadataRead(t, f, 1, "")
	if !reflect.DeepEqual(kept.Pull.Diff, p.Diff) || kept.Pull.IsDraft == nil || *kept.Pull.IsDraft != draft || kept.Pull.MergedAt != p.MergedAt {
		t.Fatal("additive/edit discarded metadata")
	}
	q.HeadSHA = strings.Repeat("d", 40)
	q.State = "open"
	w = queueEditHTTP(f, queueEditRequest(3, []QueuePullInput{q}, nil), "metadata-queue-move")
	if w.Code != 201 {
		t.Fatal(w.Code, w.Body.String())
	}
	moved := metadataRead(t, f, 1, "")
	if moved.Pull.Diff != nil || moved.Pull.IsDraft != nil || moved.Pull.MergedAt != "" {
		t.Fatal("metadata followed old head")
	}
}

// Native publication is an independent metadata writer from administrator transfer and queue edits.
func TestPullMetadataNativePublicationPreservesOptionalFactsAndClearsOnHeadChange(t *testing.T) {
	f := newAPIFixture(t)
	p := nativePull(1)
	draft := false
	p.Diff = &PullDiff{2, 3, 4}
	p.IsDraft = &draft
	p.MergedAt = "2026-01-01T00:00:00Z"
	f.observe(t, reviewRequest(0, []PullInput{p}), "metadata-additive")
	omitted := p
	omitted.Diff = nil
	omitted.IsDraft = nil
	omitted.MergedAt = ""
	attempt := nativeAttempt("metadata-native-preserve", "prepared")
	mustNativePublish(t, f, NativePublication{Pull: omitted, Attempt: &attempt})
	kept := metadataRead(t, f, 1, "")
	if !reflect.DeepEqual(kept.Pull.Diff, p.Diff) || kept.Pull.IsDraft == nil || *kept.Pull.IsDraft != draft || kept.Pull.MergedAt != p.MergedAt {
		t.Fatal("native publication discarded metadata")
	}
	omitted.HeadSHA = strings.Repeat("d", 40)
	omitted.State = "open"
	next := nativeAttempt("metadata-native-move", "prepared")
	next.HeadSHA = omitted.HeadSHA
	mustNativePublish(t, f, NativePublication{Pull: omitted, Attempt: &next})
	moved := metadataRead(t, f, 1, "")
	if moved.Pull.Diff != nil || moved.Pull.IsDraft != nil || moved.Pull.MergedAt != "" {
		t.Fatal("metadata followed old head")
	}
}

func TestPullMetadataNativeDiffPreservesLongBranchIdentity(t *testing.T) {
	f := newAPIFixture(t)
	pull := nativePull(1)
	historyObservationPost(t, f, reviewRequest(0, []PullInput{pull}), "long-branch-initial")
	branches := PullBranches{HeadRepositoryID: 701, HeadRef: strings.Repeat("h", 218), DeliveryRef: strings.Repeat("d", 218)}
	sourcePull := pull
	sourcePull.Branches = &branches
	pinned := publishTopologyFacts(t, f, sourcePull)
	pull.Diff = &PullDiff{Files: 2147483647, Additions: 2147483647, Deletions: 2147483647}
	attempt := nativeAttempt("long-branch-diff", "prepared")
	mustNativePublish(t, f, NativePublication{Pull: pull, Attempt: &attempt})
	var state, raw string
	if err := f.store.DB().QueryRow(`SELECT state,metadata_json FROM review_pull_versions WHERE project_id=? AND number=1 ORDER BY version_revision DESC LIMIT 1`, f.project).Scan(&state, &raw); err != nil {
		t.Fatal(err)
	}
	meta, err := ReadPullMetadata(raw, state)
	if err != nil || len(raw) <= 512 || !reflect.DeepEqual(meta.Branches, &branches) || !reflect.DeepEqual(meta.Diff, pull.Diff) {
		t.Fatalf("same-comparison update did not retain exact diff and identity (%d bytes): %#v, %v", len(raw), meta, err)
	}
	if got := metadataRead(t, f, 1, pinned.ID); got.Pull.Diff != nil {
		t.Fatal("pinned branch-bearing snapshot gained the later diff")
	}
	// Retained branch identity is internal metadata, not exposed by the
	// compact pull response. Verify the same pinned version in storage.
	if err := f.store.DB().QueryRow(`SELECT state,metadata_json FROM review_pull_versions
 WHERE project_id=? AND number=1 AND version_revision=?`, f.project, pinned.Revision).Scan(&state, &raw); err != nil {
		t.Fatal(err)
	}
	meta, err = ReadPullMetadata(raw, state)
	if err != nil || meta.Diff != nil || !reflect.DeepEqual(meta.Branches, &branches) {
		t.Fatalf("pinned snapshot lost branch identity or gained the later diff: %#v, %v", meta, err)
	}
	if got := metadataRead(t, f, 1, ""); !reflect.DeepEqual(got.Pull.Diff, pull.Diff) {
		t.Fatal("current read lost the diff")
	}
	if err := ValidatePullMetadataHistory(t.Context(), f.store.DB()); err != nil {
		t.Fatal(err)
	}
	if err := ValidateLegacyPullMetadataHistory(t.Context(), f.store.DB()); err == nil {
		t.Fatal("wide row was accepted by the predecessor backup validator")
	}
}

func TestPullMetadataPublishesLongBranchesAndDiffTogether(t *testing.T) {
	f := newAPIFixture(t)
	pull := nativePull(1)
	historyObservationPost(t, f, reviewRequest(0, []PullInput{pull}), "combined-initial")
	pull.Branches = &PullBranches{HeadRepositoryID: 701, HeadRef: strings.Repeat("h", 218), DeliveryRef: strings.Repeat("d", 218)}
	pull.Diff = &PullDiff{Files: 2147483647, Additions: 2147483647, Deletions: 2147483647}
	attempt := nativeAttempt("combined-long-branch", "prepared")
	mustNativePublish(t, f, NativePublication{Pull: pull, Attempt: &attempt})
	var state, raw string
	if err := f.store.DB().QueryRow(`SELECT state,metadata_json FROM review_pull_versions WHERE project_id=? AND number=1 ORDER BY version_revision DESC LIMIT 1`, f.project).Scan(&state, &raw); err != nil {
		t.Fatal(err)
	}
	meta, err := ReadPullMetadata(raw, state)
	if err != nil || len(raw) <= 512 || !reflect.DeepEqual(meta.Branches, pull.Branches) || !reflect.DeepEqual(meta.Diff, pull.Diff) {
		t.Fatalf("combined facts lost: %#v, %v", meta, err)
	}
}
