package client

import (
	"bytes"
	"context"
	"encoding/json"
	"math"
	"net/http"
	"strings"
	"unicode/utf8"

	"github.com/FireController-FireDevOps/FireController/internal/strictjson"
)

// ProjectMapChanges contains only selected edits. Nil omits a field; explicit
// empty strings/arrays and false/zero values are retained through their pointers.
// Arrays replace their selected field, preserving the server's phase-ID rules.
type ProjectMapChanges struct {
	Title       *string            `json:"title,omitempty"`
	Description *string            `json:"description,omitempty"`
	State       *string            `json:"state,omitempty"`
	Where       *string            `json:"where,omitempty"`
	Next        *string            `json:"next,omitempty"`
	Trigger     *string            `json:"trigger,omitempty"`
	Phases      *[]ProjectMapPhase `json:"phases,omitempty"`
	Links       *[]ProjectMapLink  `json:"links,omitempty"`
	Archived    *bool              `json:"archived,omitempty"`
	Position    *int64             `json:"position,omitempty"`
}

type UpdateProjectMapEntryRequest struct {
	ExpectedRevision int64             `json:"expected_revision"`
	Changes          ProjectMapChanges `json:"changes"`
}

// DecodeProjectMapChanges rejects nulls, misspellings and duplicates before
// connection setup. The server checks kind-specific validity after atomic merge.
func DecodeProjectMapChanges(data []byte) (ProjectMapChanges, error) {
	var changes ProjectMapChanges
	if len(data) > 64<<10 || strictjson.Decode(data, &changes) != nil {
		return ProjectMapChanges{}, mutationValidation()
	}
	var fields map[string]json.RawMessage
	if json.Unmarshal(data, &fields) != nil || len(fields) == 0 {
		return ProjectMapChanges{}, mutationValidation()
	}
	for _, raw := range fields {
		if bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
			return ProjectMapChanges{}, mutationValidation()
		}
	}
	candidate := make(map[string]json.RawMessage, len(fields)+2)
	for name, raw := range fields {
		candidate[name] = raw
	}
	candidate["kind"] = json.RawMessage(`"workstream"`)
	if _, ok := candidate["title"]; !ok {
		candidate["title"] = json.RawMessage(`"partial update"`)
	}
	delete(candidate, "trigger")
	encoded, _ := json.Marshal(candidate)
	// These placeholders permit shared field validation only. The server
	// checks the actual merged kind and serialized size, not this shape.
	normalized, err := decodeProjectMapEditableFields(encoded)
	if err != nil || changes.Trigger != nil && !noteText(*changes.Trigger, 8<<10, false, true) {
		return ProjectMapChanges{}, mutationValidation()
	}
	if changes.Title != nil {
		changes.Title = &normalized.Title
	}
	if changes.Phases != nil {
		changes.Phases = &normalized.Phases
	}
	if changes.Links != nil {
		changes.Links = &normalized.Links
	}
	return changes, nil
}

// json.Marshal replaces invalid UTF-8 in Go strings rather than rejecting it.
func validProjectMapChangeText(c ProjectMapChanges) bool {
	for _, text := range []*string{c.Title, c.Description, c.State, c.Where, c.Next, c.Trigger} {
		if text != nil && !utf8.ValidString(*text) {
			return false
		}
	}
	if c.Phases != nil {
		for _, p := range *c.Phases {
			if !utf8.ValidString(p.ID) || !utf8.ValidString(p.Name) || !utf8.ValidString(p.State) {
				return false
			}
		}
	}
	if c.Links != nil {
		for _, l := range *c.Links {
			if !utf8.ValidString(l.Label) || !utf8.ValidString(l.URL) {
				return false
			}
		}
	}
	return true
}

// Typed updates have no raw input document. Trim only the selected fields
// before enforcing the same encoded budget used by their outgoing request.
func normalizeTypedProjectMapChanges(c ProjectMapChanges) ProjectMapChanges {
	if c.Title != nil {
		title := strings.TrimSpace(*c.Title)
		c.Title = &title
	}
	if c.Phases != nil && *c.Phases != nil {
		phases := normalizeProjectMap(ProjectMapEditable{Phases: *c.Phases}).Phases
		c.Phases = &phases
	}
	if c.Links != nil && *c.Links != nil {
		links := normalizeProjectMap(ProjectMapEditable{Links: *c.Links}).Links
		c.Links = &links
	}
	return c
}

func ValidateUpdateProjectMapEntryRequest(request UpdateProjectMapEntryRequest) error {
	if request.ExpectedRevision < 1 || request.ExpectedRevision == math.MaxInt64 {
		return fail("invalid_revision", "Supply a writable expected map-entry revision.", "Read the entry and supply its revision explicitly.", 400)
	}
	if !validProjectMapChangeText(request.Changes) {
		return mutationValidation()
	}
	encoded, err := json.Marshal(normalizeTypedProjectMapChanges(request.Changes))
	if err != nil {
		return mutationValidation()
	}
	_, err = DecodeProjectMapChanges(encoded)
	return err
}

func (c *Client) UpdateProjectMapEntry(ctx context.Context, key, id string, request UpdateProjectMapEntryRequest) (ProjectMapReceipt, error) {
	if !validMutationKey(key) || !validID(id) {
		return ProjectMapReceipt{}, mutationValidation()
	}
	if err := ValidateUpdateProjectMapEntryRequest(request); err != nil {
		return ProjectMapReceipt{}, err
	}
	encoded, _ := json.Marshal(normalizeTypedProjectMapChanges(request.Changes))
	request.Changes, _ = DecodeProjectMapChanges(encoded)
	var result ProjectMapReceipt
	if err := c.mutate(ctx, http.MethodPatch, c.projectMapPath(id), key, request, http.StatusOK, &result); err != nil {
		return ProjectMapReceipt{}, err
	}
	if result.ID != id || !(result.Outcome == "updated" && result.Revision == request.ExpectedRevision+1 || result.Outcome == "unchanged" && result.Revision == request.ExpectedRevision) {
		return ProjectMapReceipt{}, unknownMutation("invalid_response", "The service returned an invalid map-entry receipt; its outcome is unknown.", http.StatusOK)
	}
	return result, nil
}
