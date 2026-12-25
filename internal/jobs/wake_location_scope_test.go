package jobs

import (
	"errors"
	"testing"

	"github.com/FireController-FireDevOps/FireController/internal/core"
)

func TestWakeSelfGuardKeepsSelectedActorExact(t *testing.T) {
	scope := core.Scope{WorkerID: "worker_dispatch"}
	if err := requireWakeSelf("worker_dispatch", scope); err != nil {
		t.Fatalf("selected worker cannot use its own location: %v", err)
	}
	// Check only the pure guard shared by read, claim and clear. Credential
	// binding itself is proved by the existing authorized self-claim fixture.
	var denial *core.Error
	if err := requireWakeSelf("worker_scout", scope); !errors.As(err, &denial) || denial.Code != "forbidden" || denial.Status != 403 {
		t.Fatalf("expected the guard's scope denial, got %v", err)
	}
}

func TestCanonicalWakeHostPreservesOrdinaryASCIICaseMatching(t *testing.T) {
	for input, want := range map[string]string{
		"Kiosk.Example": "kiosk.example",
		"kiosk.example": "kiosk.example",
		"":              "",
		"Café.example":  "",
		" Kiosk":        "",
	} {
		if got := canonicalWakeHost(input); got != want {
			t.Errorf("host %q: got %q, want %q", input, got, want)
		}
	}
}
