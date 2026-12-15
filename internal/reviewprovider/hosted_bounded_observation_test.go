package reviewprovider

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"
)

func TestActionsTimeUTCYearIsWireRepresentable(t *testing.T) {
	for _, raw := range []string{"0000-01-01T00:00:00+01:00", "9999-12-31T23:59:59-01:00"} {
		if _, ok := actionsTime(raw); ok {
			t.Errorf("accepted unrepresentable UTC timestamp %q", raw)
		}
	}
	got, ok := actionsTime("2026-12-16T01:02:03+01:00")
	if !ok || got.Format(time.RFC3339Nano) != "2026-12-16T00:02:03Z" {
		t.Fatalf("offset timestamp: %v, %v", got, ok)
	}
}

func TestJobLogUnverifiedTailCountsAgainstRawCap(t *testing.T) {
	out, end, err := scanJobLogWithLimit(strings.NewReader("ok\nunfinished"), 0, -1, false, true, false, 13)
	if err != nil || end != 3 || out.consumedThrough != 13 || out.Truncated {
		t.Fatalf("whole-line coverage and raw consumption differ: end=%d log=%+v err=%v", end, out, err)
	}
	markUnresumableJobLogCap(&out, true, true, out.consumedThrough, 13)
	if !out.Truncated {
		t.Fatal("unverified tail within absolute cap was not marked truncated")
	}
}

type cancelAfterReadBody struct {
	io.Reader
	cancel context.CancelFunc
}

func (b cancelAfterReadBody) Close() error { b.cancel(); return nil }

func TestBranchFactsDiscardCanceledDecodedResponses(t *testing.T) {
	for _, repository := range []bool{true, false} {
		ctx, cancel := context.WithCancel(t.Context())
		raw := `{"name":"main","commit":{"sha":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"}}`
		if repository {
			raw = `{"id":101,"full_name":"Owner/Repo","default_branch":"main"}`
		}
		g := &GitHub{baseURL: "https://api.github.com", httpClient: &http.Client{
			Transport: actionsRoundTrip(func(*http.Request) (*http.Response, error) {
				return &http.Response{StatusCode: 200, Header: make(http.Header),
					Body: cancelAfterReadBody{strings.NewReader(raw), cancel}}, nil
			}),
		}}
		if repository {
			got, err := g.BranchRepository(ctx, "owner/repo")
			if got != (Repository{}) || !errors.Is(err, context.Canceled) {
				t.Fatalf("repository identity after cancellation: %+v %v", got, err)
			}
		} else {
			got, err := g.BranchHead(ctx, "owner/repo", "main")
			if got != "" || !errors.Is(err, context.Canceled) {
				t.Fatalf("branch head after cancellation: %s %v", got, err)
			}
		}
		cancel()
	}
}
