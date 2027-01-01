package inbox

import (
	"context"
	"database/sql"
)

// RecordInstalledV7AssignmentGaps writes the seal that an earlier upgrade left.
// Nothing writes it any more, but the snapshot checks still read it.
func RecordInstalledV7AssignmentGaps(ctx context.Context, tx *sql.Tx, through int64) error {
	digest, err := retainedAssignmentGaps(ctx, tx, through)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO metadata(key,value) VALUES(?,?)`, installedV7AssignmentGaps, digest)
	return err
}
