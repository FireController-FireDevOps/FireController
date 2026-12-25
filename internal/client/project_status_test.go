package client_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/client"
	"github.com/FireController-FireDevOps/FireController/internal/computers"
	"github.com/FireController-FireDevOps/FireController/internal/instancehealth"
	"github.com/FireController-FireDevOps/FireController/internal/reviewexec"
)

// The website and agents must get one stored answer: each client read is
// compared with the request the website sends to the same running service.
func TestAgentReadsMatchTheWebsite(t *testing.T) {
	f := newMutationFixture(t)
	ctx := t.Context()
	for _, ensure := range []func() error{
		func() error { return reviewexec.EnsureSchema(ctx, f.store) },
		func() error { return reviewexec.EnsureEvidenceSchema(ctx, f.store) },
		func() error { return reviewexec.EnsureAdjudicationSchema(ctx, f.store) },
		func() error { return instancehealth.EnsureSchema(ctx, f.store) },
	} {
		if err := ensure(); err != nil {
			t.Fatal(err)
		}
	}
	e, err := reviewexec.New(f.store, []reviewexec.Capability{{ID: "test-cli", Provider: "coderabbit", Account: "synthetic", Channels: []string{"cli"}}})
	if err != nil {
		t.Fatal(err)
	}
	r := httptest.NewRequest("POST", "/", nil)
	r.SetPathValue("project_id", f.project)
	r.Header.Set("Authorization", "Bearer "+f.admin)
	r.Header.Set("X-FC-Worker", f.sender)
	scope, err := f.store.AdminScope(r)
	if err != nil {
		t.Fatal(err)
	}
	zero := int64(0)
	if _, err = e.ConfigurePolicy(ctx, scope, "policy", reviewexec.PolicyConfiguration{ExpectedRevision: &zero, RequiredChannels: []string{"cli"}}); err != nil {
		t.Fatal(err)
	}
	if _, err = e.Configure(ctx, scope, "config", reviewexec.Configuration{ExpectedRevision: &zero, CapabilityID: "test-cli", Mode: "independent", Queue: []int64{2, 3}, Channels: []string{"cli"}}); err != nil {
		t.Fatal(err)
	}
	for _, pull := range []int64{2, 3} {
		if _, err = e.Enqueue(ctx, scope, "queue-"+string(rune('0'+pull)), reviewexec.Request{ExpectedConfigurationRevision: 1, PullNumber: pull, Channel: "cli", HeadSHA: strings.Repeat("a", 40)}); err != nil {
			t.Fatal(err)
		}
	}
	job := f.call(t, http.MethodPost, "/api/v1/projects/"+f.project+"/jobs", f.admin, f.sender, map[string]string{"title": "Quiet job"})["id"].(string)
	since := time.Now().UTC().Add(-time.Hour).Format(time.RFC3339Nano)
	if _, err = f.store.DB().Exec(`INSERT INTO instance_health_issues(id,kind,subject,severity,state,first_seen_at,last_seen_at,occurrences,detail,resolved_at,resolution_note,notified_at,reminders,last_reminder_at,last_push_at,clear_pushed_at) VALUES(?,?,?,?,?,?,?,1,?,'','','',0,'','','')`,
		"health_issue_"+strings.Repeat("a", 32), "job_quiet", f.project+"/"+job, "warning", "open", since, since, "No recent progress"); err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	mux.Handle("/", f.handler)
	e.Register(mux)
	instancehealth.Register(mux, f.store, nil)
	srv := httptest.NewServer(mux)
	defer srv.Close()
	c := f.newClient(t, f.admin, f.sender, srv.URL)

	website := func(path string, headers map[string]string) map[string]any {
		t.Helper()
		r, _ := http.NewRequestWithContext(ctx, http.MethodGet, srv.URL+"/api/v1/projects/"+f.project+"/"+path, nil)
		r.Header.Set("Authorization", "Bearer "+f.admin)
		r.Header.Set("X-FC-Instance", f.store.InstanceID())
		for name, value := range headers {
			r.Header.Set(name, value)
		}
		response, err := http.DefaultClient.Do(r)
		if err != nil {
			t.Fatal(err)
		}
		defer response.Body.Close()
		var out map[string]any
		if err := json.NewDecoder(response.Body).Decode(&out); err != nil || response.StatusCode != http.StatusOK {
			t.Fatalf("%s: status %d, %v, %v", path, response.StatusCode, out, err)
		}
		delete(out, "evaluated_at")
		delete(out, "checked_at")
		return out
	}
	same := func(name string, agent any, err error, web map[string]any) {
		t.Helper()
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		raw, _ := json.Marshal(agent)
		var got map[string]any
		_ = json.Unmarshal(raw, &got)
		delete(got, "evaluated_at")
		delete(got, "checked_at")
		if !reflect.DeepEqual(got, web) {
			t.Errorf("%s differs\nagent:   %v\nwebsite: %v", name, got, web)
		}
	}

	next, err := c.NextReviews(ctx)
	same("next reviews", next, err, website("reviews/next", nil))
	if len(next.Channels) != 1 || next.Channels[0].Reason == "" {
		t.Errorf("next reviews give no reason: %+v", next)
	}
	progress, err := c.ReviewProgress(ctx, []int64{3, 2})
	same("review progress", progress, err, website("reviews/rounds/progress?pull_numbers=3,2&view=stages&include_activity_evidence=true&include_source_retry=true&include_reply_wait=true&include_queued_since=true&include_deployment_draining=true&include_hosted_cooldown=true&include_chat_limit=true&include_unreadable=true&include_confirmed_start=true&include_queue_place=true",
		map[string]string{"X-FC-Operation-Wait": "5", "X-FC-Review-Queue-Details": "v3", "X-FC-Review-Fix-Status": "v2"}))
	backup, err := c.BackupHealth(ctx)
	same("backup health", backup, err, website("backup-health", nil))
	stall := 12.5
	order, err := c.ReportComputer(ctx, computers.Report{Host: "desk", Answers: []computers.Answer{}, Reading: computers.Reading{Name: "WSL on desk", MemoryTotalMB: 8000, MemoryFreeMB: 3000, StallPercent: &stall,
		DiskTotalMB: 100, DiskFreeMB: 50, Users: []computers.User{{Program: "go", MemoryMB: 900}}, Groups: []computers.Group{{Name: "chats.service", MemoryMB: 10, LimitMB: 20}}}})
	if err != nil || order.State != computers.Tight {
		t.Fatalf("computer reading: %+v %v", order, err)
	}
	computerList, err := c.Computers(ctx)
	same("computers", computerList, err, website("health/computers", nil))
	changes, err := c.JobChanges(ctx, 0)
	same("what changed", changes, err, website("changes", nil))

	stuck, err := c.StuckWork(ctx)
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(stuck.Items)
	var items any
	_ = json.Unmarshal(raw, &items)
	web := website("health/issues?stuck_work=true", nil)["stuck_work"]
	if len(stuck.Items) != 1 || stuck.Items[0].JobID != job || !reflect.DeepEqual(items, web) {
		t.Errorf("stuck work differs: agent %v, website %v", items, web)
	}

	renamed, err := c.RenameWorker(ctx, "rename-1", f.recipient, client.RenameWorkerRequest{ExpectedName: "Recipient", Name: "Reviewer"})
	if err != nil || renamed.Name != "Reviewer" {
		t.Fatalf("rename: %+v %v", renamed, err)
	}
	_, err = c.RenameWorker(ctx, "rename-2", f.recipient, client.RenameWorkerRequest{ExpectedName: "Recipient", Name: "Other"})
	checkError(t, err, "worker_name_changed")
}
