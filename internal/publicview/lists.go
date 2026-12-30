package publicview

import (
	"encoding/json"
	"net/http"
	"net/url"
	"slices"
	"strconv"

	"github.com/FireController-FireDevOps/FireController/internal/core"
)

// A list is read whole, what is hidden is dropped, and only then is it cut into
// the visitor's pages. Cutting first would leave gaps, and has_more would count
// what the gaps hide. Older items past listPages are left out without a word.
const (
	listPages    = 10
	listPageSize = 100
)

type listed struct {
	id   string
	body json.RawMessage
}

// place is where in a list the visitor's page starts, and how long it is.
type place struct {
	After string `json:"after"` // the last item sent
	Sent  int    `json:"sent"`  // how many came before, for when that item is gone
	limit int
}

func (s *Service) place(r *http.Request, wanted read) (place, error) {
	if !slices.Contains(wanted.queries, "limit") {
		return place{}, nil
	}
	limit, err := core.PageLimit(r)
	if err != nil {
		return place{}, err
	}
	var from place
	if sealed := r.URL.Query().Get("cursor"); sealed != "" {
		cursor, err := s.store.OpenVisitorCursor(sealed)
		if err != nil {
			return place{}, err
		}
		if json.Unmarshal([]byte(cursor), &from) != nil || from.After == "" || from.Sent < 1 {
			return place{}, core.Fail("validation_failed", "Read the first page again.", http.StatusBadRequest)
		}
	}
	from.limit = limit
	return from, nil
}

// whole reads every item of a list that a visitor may see.
func (s *Service) whole(r *http.Request, wanted read, allowed access, path string, query url.Values) ([]listed, error) {
	clean := filter{s.store, allowed.Index.Slug}
	query = cloneQuery(query)
	paged := slices.Contains(wanted.queries, "limit")
	if paged {
		query.Set("limit", strconv.Itoa(listPageSize))
	}
	out := []listed{}
	for range listPages {
		value, err := s.ask(r, wanted, allowed, path, query)
		if err != nil {
			return nil, err
		}
		for _, item := range list(value, "items") {
			item, err := clean.object(item, wanted.item)
			if err != nil {
				return nil, unavailable()
			}
			body, err := json.Marshal(item)
			if err != nil {
				return nil, unavailable()
			}
			out = append(out, listed{text(item, "id"), body})
		}
		more, _ := value["has_more"].(bool)
		cursor := text(value, "cursor")
		if !paged || !more || cursor == "" {
			break
		}
		query.Set("cursor", cursor)
	}
	return out, nil
}

// part cuts one page out of a list. A list without paging is sent whole.
func (s *Service) part(items []listed, from place) ([]byte, error) {
	start := 0
	if from.After != "" {
		if i := slices.IndexFunc(items, func(item listed) bool { return item.id == from.After }); i >= 0 {
			start = i + 1
		} else {
			start = min(from.Sent-1, len(items))
		}
	}
	end := min(start+from.limit, len(items))
	if from.limit == 0 {
		end = len(items)
	}
	out := struct {
		Items   []json.RawMessage `json:"items"`
		HasMore bool              `json:"has_more"`
		Cursor  string            `json:"cursor,omitempty"`
	}{Items: []json.RawMessage{}, HasMore: end < len(items)}
	for _, item := range items[start:end] {
		out.Items = append(out.Items, item.body)
	}
	if out.HasMore {
		next, err := json.Marshal(place{After: items[end-1].id, Sent: end})
		if err != nil {
			return nil, err
		}
		if out.Cursor, err = s.store.SealVisitorCursor(string(next)); err != nil {
			return nil, err
		}
	}
	return json.Marshal(out)
}
