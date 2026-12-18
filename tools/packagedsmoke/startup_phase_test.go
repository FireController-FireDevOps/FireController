//go:build packaged_smoke

package packagedsmoke

import (
	"context"
	"database/sql"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func sanitizedBootStage(stage, recorded string, launch time.Time) string {
	at, err := time.Parse(time.RFC3339Nano, recorded)
	if err != nil || at.Before(launch) {
		return "not-observed"
	}
	switch stage {
	case "runtime configuration":
		return "runtime-configuration"
	case "daemon schema setup":
		return "schema-setup"
	case "managed backup startup validation":
		return "backup-validation"
	case "service initialization":
		return "service-initialization"
	case "serving":
		return "serving-recorded"
	default:
		return "not-observed"
	}
}

// This fixture-only probe runs on failure. It cannot change readiness or the
// five-second watchdog, and it never emits raw database or process diagnostics.
func readSanitizedBootStage(data string, launch time.Time) string {
	path := filepath.Join(data, "firecontroller.sqlite")
	if info, err := os.Lstat(path); err != nil || !info.Mode().IsRegular() {
		return "not-observed"
	}
	path = filepath.ToSlash(path)
	if !strings.HasPrefix(path, "/") {
		path = "/" + path
	}
	u := url.URL{Scheme: "file", Path: path, RawQuery: "mode=ro"}
	db, err := sql.Open("sqlite", u.String())
	if err != nil {
		return "not-observed"
	}
	defer db.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	var stage, recorded string
	if err := db.QueryRowContext(ctx, `SELECT COALESCE(m.value,''),b.started_at
 FROM instance_boots b LEFT JOIN metadata m ON m.key='instance_health:boot_stage:'||b.id
 ORDER BY b.rowid DESC LIMIT 1`).Scan(&stage, &recorded); err != nil {
		return "not-observed"
	}
	return sanitizedBootStage(stage, recorded, launch)
}

func TestPackagedStartupPhaseDoesNotReportStaleOrUnknownStage(t *testing.T) {
	at := time.Unix(100, 0)
	for _, tc := range []struct{ stage, recorded, want string }{
		{"daemon schema setup", at.Format(time.RFC3339Nano), "schema-setup"},
		{"serving", at.Add(-time.Second).Format(time.RFC3339Nano), "not-observed"},
		{"unrecognized fixture text", at.Format(time.RFC3339Nano), "not-observed"},
		{"runtime configuration", "invalid", "not-observed"},
	} {
		if got := sanitizedBootStage(tc.stage, tc.recorded, at); got != tc.want {
			t.Fatalf("phase=%s want=%s", got, tc.want)
		}
	}
	if got := readSanitizedBootStage(t.TempDir(), at); got != "not-observed" {
		t.Fatalf("missing fixture phase=%s", got)
	}
}

func TestPackagedStartupPhaseReadsOnlyCurrentBootRow(t *testing.T) {
	dir := t.TempDir()
	db, err := sql.Open("sqlite", filepath.Join(dir, "firecontroller.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	at := time.Unix(100, 0).UTC()
	if _, err = db.Exec(`CREATE TABLE instance_boots(id TEXT PRIMARY KEY, started_at TEXT NOT NULL);
 CREATE TABLE metadata(key TEXT PRIMARY KEY,value TEXT);
 INSERT INTO instance_boots VALUES('old',?),('current',?);
 INSERT INTO metadata VALUES('instance_health:boot_stage:old','serving'),('instance_health:boot_stage:current','managed backup startup validation')`, at.Add(-time.Second).Format(time.RFC3339Nano), at.Add(time.Millisecond).Format(time.RFC3339Nano)); err != nil {
		t.Fatal(err)
	}
	if got := readSanitizedBootStage(dir, at); got != "backup-validation" {
		t.Fatalf("current boot phase=%s", got)
	}
}
