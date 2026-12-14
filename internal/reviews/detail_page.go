package reviews

import (
	"encoding/json"
	"net/url"
	"strconv"

	"github.com/benhook1013/FireController/internal/core"
)

type runDetailPage struct {
	limit  int
	filter string
}

func selectRunDetailPage(store *core.Store, scope core.Scope, q url.Values, runID string) (runDetailPage, string, int, error) {
	snapshot := q.Get("snapshot")
	invalid := func() (runDetailPage, string, int, error) {
		return runDetailPage{}, "", 0, validationError("Use page=true and its original run detail cursor, limit and snapshot.")
	}
	if !q.Has("page") {
		if q.Has("cursor") || q.Has("limit") {
			return invalid()
		}
		return runDetailPage{}, snapshot, 0, nil
	}
	if q.Get("page") != "true" || q.Has("view") {
		return invalid()
	}
	limit := 20
	if q.Has("limit") {
		var err error
		limit, err = strconv.Atoi(q.Get("limit"))
		if err != nil || limit < 1 || limit > 100 || strconv.Itoa(limit) != q.Get("limit") {
			return invalid()
		}
	}
	page := runDetailPage{limit: limit, filter: "reviews.run-detail:v1:" + runID + ":" + strconv.Itoa(limit)}
	if !q.Has("cursor") {
		return page, snapshot, 0, nil
	}
	if q.Get("cursor") == "" {
		return invalid()
	}
	after, err := store.ParseCursor(scope, page.filter, q.Get("cursor"))
	if err != nil {
		return runDetailPage{}, "", 0, err
	}
	pinned, pos, err := decodePosition(after)
	if err != nil || pinned == "" || pos >= 99 || snapshot != "" && snapshot != pinned {
		return invalid()
	}
	return page, pinned, pos + 1, nil
}

// Size the actual HTTP envelope and choose a complete prefix. Every page is
// bound to the same immutable snapshot and keeps its canonical run counters.
func (page runDetailPage) pack(store *core.Store, scope core.Scope, full RunDetailResponse, start int) (RunDetailResponse, error) {
	out := full
	if start < 0 || start > len(full.Findings) || start == len(full.Findings) && start != 0 {
		return out, validationError("Use the original run detail cursor.")
	}
	out.Findings = full.Findings[start:start]
	size, err := encodedRunDetailSize(out)
	if err != nil {
		return out, err
	}
	for i := start; i < min(start+page.limit, len(full.Findings)); i++ {
		b, err := json.Marshal(full.Findings[i])
		if err != nil {
			return out, err
		}
		size += len(b)
		if i > start {
			size++
		}
		if size > maxRunDetailBytes {
			break
		}
		cursor := ""
		overhead := 0
		if i+1 < len(full.Findings) {
			cursor = store.Cursor(scope, page.filter, encodePosition(full.SnapshotID, i))
			// Store cursors are URL-safe, but encode exactly rather than assume.
			encoded, _ := json.Marshal(cursor)
			overhead = len(`,"cursor":`) + len(encoded)
		}
		if size+overhead <= maxRunDetailBytes {
			out.Findings = full.Findings[start : i+1]
			out.Cursor = cursor
		}
	}
	if start < len(full.Findings) && len(out.Findings) == 0 {
		return out, core.Fail("response_too_large", "The complete retained finding exceeds the response limit.", 500)
	}
	return out, nil
}
