package mcpadapter

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"testing/synctest"
	"time"
)

func TestExistingManagementSchemasAndMalformedInputsStayLocal(t *testing.T) {
	names := map[string]bool{}
	for _, d := range existingManagementDefinitions() {
		if names[d.name] || d.schema["additionalProperties"] != false {
			t.Fatal("ambiguous management tool", d.name)
		}
		names[d.name] = true
		for _, raw := range []json.RawMessage{[]byte(`null`), []byte(`{"project_id":"other-project"}`), []byte(`{"document":{},"idempotency_key":"a","idempotency_key":"b"}`)} {
			if _, err := parseExistingManagementArguments(d.name, raw); err == nil {
				t.Fatal("unsafe outer arguments accepted", d.name, string(raw))
			}
		}
	}
	for name, raw := range map[string]string{
		"publication_unpublish": `{"expected_revision":null,"idempotency_key":"chosen"}`,
		"presentation_replace":  `{"document":{},"idempotency_key":"chosen"}`,
		"review_import_apply":   `{"document":{},"preview_sha256":"short","idempotency_key":"chosen"}`,
	} {
		if _, err := parseExistingManagementArguments(name, []byte(raw)); err == nil {
			t.Fatal("malformed native input accepted", name)
		}
	}
}

func TestReviewManagementToolDescriptionsStateAuthority(t *testing.T) {
	want := map[string]bool{
		"review_import_preview":             false,
		"review_import_apply":               false,
		"review_transfer_preview":           false,
		"review_transfer_apply":             false,
		"review_round_adoption_preview":     true,
		"review_round_adoption_apply":       true,
		"review_obligations_import_preview": true,
		"review_obligations_import_apply":   true,
		"review_queue_edit":                 false,
	}
	definitions := append(existingManagementDefinitions(), adoptionDefinitions()...)
	definitions = append(definitions, queueEditDefinition())
	for _, d := range definitions {
		workerRequired, ok := want[d.name]
		if !ok {
			continue
		}
		authority := "Requires project management or instance administration"
		if !strings.Contains(d.description, authority) || workerRequired && !strings.Contains(d.description, "valid project worker") {
			t.Errorf("%s omits its required authority: %s", d.name, d.description)
		}
		delete(want, d.name)
	}
	if len(want) != 0 {
		t.Fatalf("management tools missing from discovery: %v", want)
	}
}

func TestPresentationReplacementRequiresExplicitRevision(t *testing.T) {
	for name, document := range map[string]string{
		"missing":          `{"presentation":{"name":"Selected"}}`,
		"null":             `{"expected_revision":null,"presentation":{"name":"Selected"}}`,
		"duplicate":        `{"expected_revision":0,"expected_revision":1,"presentation":{"name":"Selected"}}`,
		"unknown":          `{"expected_revision":0,"unknown":true,"presentation":{"name":"Selected"}}`,
		"mis-cased":        `{"Expected_Revision":0,"presentation":{"name":"Selected"}}`,
		"string":           `{"expected_revision":"0","presentation":{"name":"Selected"}}`,
		"negative":         `{"expected_revision":-1,"presentation":{"name":"Selected"}}`,
		"fractional":       `{"expected_revision":0.5,"presentation":{"name":"Selected"}}`,
		"exhausted":        `{"expected_revision":9223372036854775807,"presentation":{"name":"Selected"}}`,
		"nested-unknown":   `{"expected_revision":0,"presentation":{"name":"Selected","unknown":true}}`,
		"nested-duplicate": `{"expected_revision":0,"presentation":{"name":"Selected","name":"Other"}}`,
	} {
		t.Run(name, func(t *testing.T) {
			raw := `{"document":` + document + `,"idempotency_key":"chosen"}`
			if _, err := parseExistingManagementArguments("presentation_replace", []byte(raw)); err == nil {
				t.Fatal("malformed revision document accepted", document)
			}
		})
	}
	for _, revision := range []string{"0", "1", "9223372036854775806"} {
		raw := `{"document":{"expected_revision":` + revision + `,"presentation":{"name":"Selected"}},"idempotency_key":"chosen"}`
		args, err := parseExistingManagementArguments("presentation_replace", []byte(raw))
		if err != nil || args == nil {
			t.Fatal("explicit valid revision rejected", revision, err)
		}
		encoded, err := json.Marshal(args.presentation.ExpectedRevision)
		if err != nil || string(encoded) != revision {
			t.Fatal("explicit revision changed", revision, string(encoded), err)
		}
	}
}

func TestPresentationReplacementRejectsExplicitNullConfig(t *testing.T) {
	for _, field := range []string{"name", "brand_name", "tagline", "headings", "theme"} {
		t.Run(field, func(t *testing.T) {
			config := map[string]any{"name": "Selected", field: nil}
			raw, err := json.Marshal(map[string]any{"document": map[string]any{"expected_revision": 7, "presentation": config}, "idempotency_key": "chosen"})
			if err != nil {
				t.Fatal(err)
			}
			if _, err := parseExistingManagementArguments("presentation_replace", raw); err == nil {
				t.Fatal("explicit null accepted", field)
			}
		})
	}
	raw := `{"document":{"expected_revision":7,"presentation":{"name":"Selected","brand_name":"Custom","tagline":"Custom tagline","headings":{},"theme":{}}},"idempotency_key":"chosen"}`
	args, err := parseExistingManagementArguments("presentation_replace", []byte(raw))
	if err != nil || args.presentation.ExpectedRevision != 7 || args.presentation.Presentation.BrandName != "Custom" {
		t.Fatal("valid replacement changed", args, err)
	}
}

func TestHistoryMCPManagementFitsLiveWaitAfterBootstrap(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		for _, tc := range []struct {
			name       string
			reserve    time.Duration
			wantBudget time.Duration
			wantAtCap  int
		}{
			{"history_collection_enqueue", 10 * time.Second, 22 * time.Second, 36},
			{"history_collection_read", 5 * time.Second, 17 * time.Second, 41},
		} {
			args := &existingManagementArgs{name: tc.name, input: existingManagementInput{WaitSeconds: 50}}
			if got := existingManagementBudget(args); got != 55*time.Second {
				t.Fatalf("%s total budget = %s, want 55s", tc.name, got)
			}
			ctx, cancel := context.WithTimeout(t.Context(), 55*time.Second)
			time.Sleep(9 * time.Second)
			if got := existingHistoryWaitSeconds(ctx, args.input.WaitSeconds, tc.reserve); got != tc.wantAtCap {
				t.Fatalf("%s forwarded wait = %ds, want %ds after 9s bootstrap", tc.name, got, tc.wantAtCap)
			}
			cancel()

			args.input.WaitSeconds = 2
			if got := existingManagementBudget(args); got != tc.wantBudget {
				t.Fatalf("%s default wait budget = %s, want %s", tc.name, got, tc.wantBudget)
			}
			ctx, cancel = context.WithTimeout(t.Context(), existingManagementBudget(args))
			time.Sleep(9 * time.Second)
			if got := existingHistoryWaitSeconds(ctx, 2, tc.reserve); got != 2 {
				t.Fatalf("%s shortened a fitting wait to %ds", tc.name, got)
			}
			cancel()

			args.input.WaitSeconds = 0
			if got := existingManagementBudget(args); got != 15*time.Second {
				t.Fatalf("%s zero wait budget = %s", tc.name, got)
			}
			if got := existingHistoryWaitSeconds(t.Context(), 0, tc.reserve); got != 0 {
				t.Fatalf("%s made an explicit zero wait for %ds", tc.name, got)
			}
		}
	})
}

func TestHistoryMCPCaptureBudgetRetainsBodyAndCallerLimit(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		args := &existingManagementArgs{name: "history_collection_capture_read"}
		if got := existingManagementBudget(args); got != 30*time.Second {
			t.Fatalf("capture command budget = %s, want 30s", got)
		}
		for _, parentLimit := range []time.Duration{17 * time.Second, 45 * time.Second} {
			parent, stop := context.WithTimeout(t.Context(), parentLimit)
			ctx, cancel := context.WithTimeout(parent, existingManagementBudget(args))
			time.Sleep(13 * time.Second) // local identity + initial response phases
			if d, _ := ctx.Deadline(); time.Until(d) != min(30*time.Second, parentLimit)-13*time.Second {
				t.Fatalf("capture body deadline does not honor phase and parent budgets: %v", d)
			}
			time.Sleep(3 * time.Second)
			if ctx.Err() != nil {
				t.Fatalf("capture body that fits both budgets expired: %v", ctx.Err())
			}
			cancel()
			stop()
		}
	})
}
