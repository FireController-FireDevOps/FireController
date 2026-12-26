package backup

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"

	"github.com/FireController-FireDevOps/FireController/internal/core"
)

// ErrReleaseMismatch marks a backup whose database layout versions differ from
// this release's. Only a release with that same layout can restore it.
var ErrReleaseMismatch = errors.New("backup has another release's database layout")

var (
	releaseCommit = regexp.MustCompile(`^[0-9a-f]{40}$`)
	layoutDomain  = regexp.MustCompile(`^[a-z][a-z0-9_]{0,63}$`)
)

const maxLayoutDifferences = 6

// releaseMismatch names the release the backup needs, or the layout versions
// that identify it in docs/restore-old-backup.md. Text from the backup is
// printed only when it has the expected shape.
func releaseMismatch(ctx context.Context, db sqlReader, base int, versions map[string]int) error {
	want := core.BaselineDomainVersions()
	var differences []string
	if base != core.SchemaVersion {
		differences = append(differences, fmt.Sprintf("base %d, here %d", base, core.SchemaVersion))
	}
	domains := maps.Clone(want)
	maps.Copy(domains, versions)
	for _, domain := range slices.Sorted(maps.Keys(domains)) {
		if domain == core.RestoreHistoryDomain || versions[domain] == want[domain] || !layoutDomain.MatchString(domain) {
			continue
		}
		differences = append(differences, fmt.Sprintf("%s %d, here %d", domain, versions[domain], want[domain]))
	}
	if extra := len(differences) - maxLayoutDifferences; extra > 0 {
		differences = append(differences[:maxLayoutDifferences], fmt.Sprintf("and %d more", extra))
	}
	message := "This backup has another release's database layout (" + strings.Join(differences, "; ") + "). "
	var release string
	if db.QueryRowContext(ctx, `SELECT value FROM metadata WHERE key=?`, core.ReleaseKey).Scan(&release) == nil && releaseCommit.MatchString(release) {
		message += "Restore it with the release that wrote it, " + release + "."
	} else {
		message += "It does not name the release that wrote it; find it from these versions."
	}
	return errors.Join(core.Fail("backup_invalid", message+" See docs/restore-old-backup.md.", 400), ErrReleaseMismatch)
}
