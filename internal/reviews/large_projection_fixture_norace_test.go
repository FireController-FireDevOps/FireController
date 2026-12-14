//go:build !race

package reviews

import "testing"

func newLargeProjectionAPIFixture(t *testing.T) *apiFixture {
	t.Helper()
	return newAPIFixture(t)
}
