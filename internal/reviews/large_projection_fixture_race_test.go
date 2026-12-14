//go:build race

package reviews

import (
	"testing"
	"time"

	"github.com/benhook1013/FireController/internal/core"
)

func newLargeProjectionAPIFixture(t *testing.T) *apiFixture {
	t.Helper()
	return newAPIFixtureWithSchema(t, EnsureSchema, core.WithRaceFixtureForegroundWorkTimeout(10*time.Second))
}
