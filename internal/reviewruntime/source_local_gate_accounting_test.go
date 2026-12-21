package reviewruntime

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/reviewexec"
	"github.com/FireController-FireDevOps/FireController/internal/reviewprovider"
)

type sourceLocalGateAccountingFixture struct {
	err       error
	repoReads int
	pullReads int
}

func (f *sourceLocalGateAccountingFixture) Repository(context.Context, int64) (reviewprovider.Repository, error) {
	f.repoReads++
	return reviewprovider.Repository{}, f.err
}

func (f *sourceLocalGateAccountingFixture) Pull(context.Context, string, int64) (reviewprovider.Pull, error) {
	f.pullReads++
	return reviewprovider.Pull{}, errors.New("fixture did not establish source")
}

func TestFinalSourceReadPreservesTypedRetainedGateReason(t *testing.T) {
	at := time.Date(2026, time.December, 20, 0, 0, 0, 0, time.UTC)
	typed := reviewprovider.RetainedGitHubRateLimit("synthetic retained source observation", 0,
		reviewprovider.RetryTimingEvidence{State: "proven", ObservedAt: at, NotBefore: at.Add(time.Minute)})
	for _, channel := range []string{"cli", "hosted"} {
		t.Run(channel, func(t *testing.T) {
			source := &sourceLocalGateAccountingFixture{err: fmt.Errorf("local fixture: %w", typed)}
			reads := newSourceReads(source)
			o := reviewexec.Operation{Channel: channel, PullNumber: 1, HeadSHA: strings.Repeat("a", 40)}
			config := reviewexec.Configuration{Mode: "independent", Queue: []int64{1}, Channels: []string{channel}}
			var err error
			fallback := "source_changed"
			if channel == "cli" {
				err = reviewexec.RecheckSource(t.Context(), reads, 42, config, operationRequest(o), reviewexec.SourcePlan{})
			} else {
				fallback = "source_admission_changed"
				_, _, err = resolveReviewSource(t.Context(), nil, reads, 42, config, o)
			}
			if !errors.Is(err, typed) || source.repoReads != 1 || source.pullReads != 0 {
				t.Fatalf("expected one source check and its exact typed stop; err=%v repo=%d pull=%d",
					err, source.repoReads, source.pullReads)
			}
			if got := actionRefusalReason(err, fallback); got != "provider_rate_limited" {
				t.Fatalf("local retained rate stop accounted as %q", got)
			}
			if got := actionRefusalReason(errors.New("provider_rate_limited"), fallback); got != fallback {
				t.Fatalf("untyped text incorrectly promoted to %q", got)
			}
		})
	}
}
