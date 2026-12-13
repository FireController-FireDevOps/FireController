package reviewexec

import (
	"strconv"
	"testing"
)

func TestExecutionConfigurationSizeIncludesFinalRevisionAndPause(t *testing.T) {
	var prior int64 = 8
	c := Configuration{
		ExpectedRevision: &prior,
		CapabilityID:     "configured-provider",
		Mode:             "independent",
		QueueSortMode:    "manual",
		Channels:         []string{"cli"},
		Paused:           true,
		Queue:            []int64{},
	}
	// Size ordinary canonical JSON at the boundary without involving any persisted rows.
	remaining := maxExecutionConfigurationBytes - len(encoded(c))
	for pull := int64(10_000_000); remaining >= 10; pull++ {
		remaining -= len(strconv.FormatInt(pull, 10)) + 1
		if len(c.Queue) == 0 {
			remaining++ // The first array item has no comma.
		}
		c.Queue = append(c.Queue, pull)
	}
	if remaining > 1 {
		c.Queue = append(c.Queue, int64(1))
	}
	body := encoded(c)
	if err := validateExecutionConfigurationSize(body); err != nil {
		t.Fatalf("valid near-limit configuration was refused: %v", err)
	}
	if len(body) < maxExecutionConfigurationBytes-9 {
		t.Fatalf("fixture is not near the byte limit: %d", len(body))
	}
	// Both the numeric revision length and the paused value contribute serialized bytes.
	var next int64 = 100_000_000_000_000_000
	c.ExpectedRevision = &next
	c.Paused = false
	if err := validateExecutionConfigurationSize(encoded(c)); err == nil {
		t.Fatal("oversize expanded configuration was accepted")
	}
}
