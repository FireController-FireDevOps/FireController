package reviewprovider

import (
	"io"
	"strings"
	"testing"
)

func TestActionsJobLogProjectedTotalsAndSkippedPageBytes(t *testing.T) {
	const text = "zero\nfirst\nsecond\n"
	got, err := scanJobLogPageWithin(t.Context(), strings.NewReader(text), 0, int64(len(text)), 5, false, 100)
	if err != nil || got.StorageTotalBytes == nil || *got.StorageTotalBytes != int64(len(text)) ||
		got.PageSkippedBytes != 5 || len(got.Page) != 2 || got.TotalBytesUnknown {
		t.Fatalf("framed page: %+v, %v", got, err)
	}
	got, err = scanJobLogPageWithin(t.Context(), strings.NewReader(text), 0, int64(len(text)), 0, false, 7)
	if err != nil || !got.Truncated || got.TotalBytes != 5 ||
		got.StorageTotalBytes == nil || *got.StorageTotalBytes != int64(len(text)) {
		t.Fatalf("known storage size and incomplete prefix: %+v, %v", got, err)
	}
	got, err = scanJobLogPageWithin(t.Context(), io.MultiReader(strings.NewReader("zero\n"), interruptedLogFixture{}), 0, -1, 0, false, 100)
	if err != nil || !got.TotalBytesUnknown || got.StorageTotalBytes != nil || got.TotalBytes != 5 {
		t.Fatalf("unframed interrupted prefix: %+v, %v", got, err)
	}
}
