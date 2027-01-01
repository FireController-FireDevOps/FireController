package backup

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/FireController-FireDevOps/FireController/internal/reviewexec"
)

// Keep the retained Hosted request on PR2 intact. Flag round trips use a
// separately configured synthetic target instead of bypassing duplicate intent.
func configureReviewOrderTarget(t *testing.T, f *restoreFixture, e *reviewexec.Engine) {
	t.Helper()
	one := int64(1)
	if _, err := e.Configure(t.Context(), routePolicyInventoryScope(t, f), "flag-test-target", reviewexec.Configuration{ExpectedRevision: &one, CapabilityID: "restore-cap", Mode: "independent", Queue: []int64{2, 4}, Channels: []string{"hosted"}}); err != nil {
		t.Fatal(err)
	}
}

func reviewOrderFixture(t *testing.T, allow bool) *restoreFixture {
	t.Helper()
	f, _ := reviewOrderFixtureWithReceipt(t, allow)
	return f
}

func reviewOrderFixtureWithReceipt(t *testing.T, allow bool) (*restoreFixture, string) {
	t.Helper()
	f := newRestoreFixture(t)
	if !allow {
		return f, ""
	}
	e, err := reviewexec.New(f.store, []reviewexec.Capability{{ID: "restore-cap", Provider: "coderabbit", Account: "fixture-account", Channels: []string{"hosted"}, Fingerprint: strings.Repeat("f", 64)}})
	if err != nil {
		t.Fatal(err)
	}
	configureReviewOrderTarget(t, f, e)
	body, err := e.Enqueue(t.Context(), routePolicyInventoryScope(t, f), "explicit-order-backup", reviewexec.Request{ExpectedConfigurationRevision: 2, PullNumber: 4, Channel: "hosted", HeadSHA: strings.Repeat("a", 40)})
	if err != nil {
		t.Fatal("enqueue explicit operation", err)
	}
	id := flagFixtureOperation(t, body)
	if _, err := f.store.DB().Exec(`UPDATE review_operations SET allow_out_of_order=1 WHERE id=?`, id); err != nil {
		t.Fatal("seed canonical retained review-order flag", err)
	}
	return f, id
}

func flagFixtureOperation(t *testing.T, body []byte) string {
	t.Helper()
	var receipt reviewexec.Receipt
	if err := json.Unmarshal(body, &receipt); err != nil || receipt.ID == "" {
		t.Fatal("missing fixture enqueue receipt", err)
	}
	return receipt.ID
}

func flagFixturePreviousOperation(t *testing.T, f *restoreFixture) string {
	t.Helper()
	var id string
	if err := f.store.DB().QueryRow(`SELECT id FROM review_operations WHERE project_id=? AND pull_number=2`, f.project).Scan(&id); err != nil {
		t.Fatal("missing previously retained operation", err)
	}
	return id
}

func TestReviewOrderInventoryRoundTripRetainsExplicitChoice(t *testing.T) {
	f, explicitID := reviewOrderFixtureWithReceipt(t, true)
	previousID := flagFixturePreviousOperation(t, f)
	before := backupRows(t, f.store.DB())
	bundle := restoreBundle(t, f)
	immutable := restoreTree(t, bundle.Path)
	if _, err := Inspect(t.Context(), bundle.Path); err != nil {
		t.Fatal(err)
	}
	destination := filepath.Join(t.TempDir(), "inactive-explicit-order")
	if _, err := Restore(t.Context(), bundle.Path, destination); err != nil {
		t.Fatal(err)
	}
	db, err := openSnapshot(t.Context(), filepath.Join(destination, "firecontroller.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var explicit int
	if err = db.QueryRow(`SELECT allow_out_of_order FROM review_operations WHERE id=?`, explicitID).Scan(&explicit); err != nil || explicit != 1 {
		t.Fatal("explicit order choice not retained", explicit, err)
	}
	if err = db.QueryRow(`SELECT allow_out_of_order FROM review_operations WHERE id=?`, previousID).Scan(&explicit); err != nil || explicit != 0 {
		t.Fatal("previous operation changed its default order flag", explicit, err)
	}
	retained := backupRows(t, db)
	for table, rows := range before {
		if table != "metadata" && table != "credentials" && retained[table] != rows {
			t.Fatalf("restore changed %s", table)
		}
	}
	if !reflect.DeepEqual(before, backupRows(t, f.store.DB())) || !reflect.DeepEqual(immutable, restoreTree(t, bundle.Path)) {
		t.Fatal("backup round trip changed source or sealed bundle")
	}
}

func TestReviewOrderInventoryRejectsForgedAutomaticSelectionChild(t *testing.T) {
	f, selectionID := selectionInventoryFixture(t, "selected")
	bundle := restoreBundle(t, f)
	mutateBundleSQL(t, bundle.Path, `UPDATE review_operations SET allow_out_of_order=1 WHERE id=(SELECT operation_id FROM review_selections WHERE id=?)`, selectionID)
	assertCurrentSummaryInventoryRefused(t, bundle, true)
}

func TestReviewOrderInventoryRejectsResealedInvalidStorage(t *testing.T) {
	for _, tc := range []struct{ name, value string }{
		{"blob", `x'01'`},
		{"out-of-range", `2`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := reviewOrderFixture(t, true)
			bundle := restoreBundle(t, f)
			mutateBundleSQL(t, bundle.Path, `PRAGMA ignore_check_constraints=ON; UPDATE review_operations SET allow_out_of_order=`+tc.value+` WHERE allow_out_of_order=1`)
			assertCurrentSummaryInventoryRefused(t, bundle, true)
		})
	}
}

func TestReviewOrderInventoryRejectsResealedInvalidColumnContract(t *testing.T) {
	for _, tc := range []struct{ name, old, replacement string }{
		{"nullable", "allow_out_of_order INTEGER NOT NULL", "allow_out_of_order INTEGER"},
		{"check", " CHECK(allow_out_of_order IN (0,1))", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := reviewOrderFixture(t, false)
			bundle := restoreBundle(t, f)
			mutateBundleSQL(t, bundle.Path, `PRAGMA writable_schema=ON; UPDATE sqlite_schema SET sql=replace(sql,?,?) WHERE type='table' AND name='review_operations'; PRAGMA writable_schema=OFF`, tc.old, tc.replacement)
			assertCurrentSummaryInventoryRefused(t, bundle, false)
		})
	}
}

func TestReviewOrderInventoryRejectsResealedNullStorage(t *testing.T) {
	f := reviewOrderFixture(t, false)
	bundle := restoreBundle(t, f)
	const canonical = "allow_out_of_order INTEGER NOT NULL DEFAULT 0"
	const nullable = "allow_out_of_order INTEGER DEFAULT 0"
	mutateBundleSQL(t, bundle.Path, `PRAGMA writable_schema=ON; UPDATE sqlite_schema SET sql=replace(sql,?,?) WHERE type='table' AND name='review_operations'; PRAGMA writable_schema=OFF`, canonical, nullable)
	mutateBundleSQL(t, bundle.Path, `UPDATE review_operations SET allow_out_of_order=NULL`)
	mutateBundleSQL(t, bundle.Path, `PRAGMA writable_schema=ON; UPDATE sqlite_schema SET sql=replace(sql,?,?) WHERE type='table' AND name='review_operations'; PRAGMA writable_schema=OFF`, nullable, canonical)
	assertCurrentSummaryInventoryRefused(t, bundle, true)
	if _, err := os.Lstat(filepath.Join(bundle.Path, "firecontroller.sqlite")); err != nil {
		t.Fatal(err)
	}
}

func TestReviewFileLimitOverrideBackupRoundTripAndInvalidFlags(t *testing.T) {
	f := reviewOrderFixture(t, false)
	e, err := reviewexec.New(f.store, []reviewexec.Capability{{ID: "restore-cap", Provider: "coderabbit", Account: "fixture-account", Channels: []string{"hosted"}, Fingerprint: strings.Repeat("f", 64)}})
	if err != nil {
		t.Fatal(err)
	}
	configureReviewOrderTarget(t, f, e)
	previousID := flagFixturePreviousOperation(t, f)
	body, err := e.Enqueue(t.Context(), routePolicyInventoryScope(t, f), "override", reviewexec.Request{ExpectedConfigurationRevision: 2, PullNumber: 4, Channel: "hosted", HeadSHA: strings.Repeat("a", 40)})
	if err != nil {
		t.Fatal(err)
	}
	explicitID := flagFixtureOperation(t, body)
	if _, err := f.store.DB().Exec(`UPDATE review_operations SET override_file_limit=1 WHERE id=?`, explicitID); err != nil {
		t.Fatal("seed canonical retained review-file-limit flag", err)
	}
	bundle := restoreBundle(t, f)
	destination := filepath.Join(t.TempDir(), "override-restored")
	if _, err := Restore(t.Context(), bundle.Path, destination); err != nil {
		t.Fatal("restore", err)
	}
	db, err := openSnapshot(t.Context(), filepath.Join(destination, "firecontroller.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var flag int
	if err = db.QueryRow(`SELECT override_file_limit FROM review_operations WHERE id=?`, explicitID).Scan(&flag); err != nil || flag != 1 {
		t.Fatal("override lost", flag, err)
	}
	if err = db.QueryRow(`SELECT override_file_limit FROM review_operations WHERE id=?`, previousID).Scan(&flag); err != nil || flag != 0 {
		t.Fatal("previous operation changed its default file-limit flag", flag, err)
	}
	mutateBundleSQL(t, bundle.Path, `PRAGMA ignore_check_constraints=ON;UPDATE review_operations SET override_file_limit=2 WHERE id=?`, explicitID)
	assertCurrentSummaryInventoryRefused(t, bundle, true)
}
func TestReviewFileLimitOverrideRejectsAutomaticSelectionChild(t *testing.T) {
	f, id := selectionInventoryFixture(t, "selected")
	bundle := restoreBundle(t, f)
	mutateBundleSQL(t, bundle.Path, `UPDATE review_operations SET override_file_limit=1 WHERE id=(SELECT operation_id FROM review_selections WHERE id=?)`, id)
	assertCurrentSummaryInventoryRefused(t, bundle, true)
}
