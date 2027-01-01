// Package coordimport validates and retains prepared native coordination history.
package coordimport

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/FireController-FireDevOps/FireController/internal/coordimportmodel"
	"github.com/FireController-FireDevOps/FireController/internal/core"
)

type Batch = coordimportmodel.Batch
type ApplyRequest = coordimportmodel.ApplyRequest
type Counts = coordimportmodel.Counts
type Preview = coordimportmodel.Preview
type Mapping = coordimportmodel.Mapping
type Receipt = coordimportmodel.Receipt
type MessageMapping = coordimportmodel.MessageMapping

const Domain = "coordination_import"

func EnsureSchema(ctx context.Context, store *core.Store) error {
	return store.EnsureSchema(ctx, Domain)
}

func conflict() error {
	return core.Fail("coordination_import_conflict", "The destination revision or a retained source mapping conflicts; inspect the destination and preview again.", 409)
}
func digest(data []byte) string { sum := sha256.Sum256(data); return hex.EncodeToString(sum[:]) }

// SQLite stores TEXT as UTF-8 or UTF-16. Bound bytes before scanning,
// then keep the canonical UTF-8 checks on the projected values.
const importStorageTextScale = `(SELECT CASE encoding WHEN 'UTF-8' THEN 1 WHEN 'UTF-16le' THEN 2 WHEN 'UTF-16be' THEN 2 END FROM pragma_encoding)`

func validHash(s string) bool { return len(s) == 64 && strings.Trim(s, "0123456789abcdef") == "" }

func validSource(source string) bool {
	return source != "" && len(source) <= 200 && utf8.ValidString(source) &&
		strings.TrimSpace(source) == source && strings.IndexFunc(source, unicode.IsControl) < 0
}

func resourceID(project, source, kind, parent, key string) string {
	body, _ := json.Marshal([]string{project, source, kind, parent, key})
	return kind + "_" + digest(body)[:32]
}
