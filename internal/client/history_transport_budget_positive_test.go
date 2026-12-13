package client

import (
	"testing"
	"time"
)

func TestHistoryTransportBudgetKeepsDomainHeadroom(t *testing.T) {
	history := sourceWaitOptions{seconds: 2, budget: HistoryCollectionBudget}
	other := sourceWaitOptions{seconds: 2}
	if got := history.requestBudget(); got != 7*time.Second {
		t.Fatalf("history request budget = %s, want 7s", got)
	}
	if got := other.requestBudget(); got != 5*time.Second {
		t.Fatalf("other request budget = %s, want 5s", got)
	}
	history.seconds = 0
	if got := history.requestBudget(); got != 5*time.Second {
		t.Fatalf("immediate history request budget = %s, want 5s", got)
	}
}
