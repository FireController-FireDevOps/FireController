package publicsite

import (
	"context"
	"database/sql"
	"errors"

	"github.com/FireController-FireDevOps/FireController/internal/core"
	"github.com/FireController-FireDevOps/FireController/internal/publicsitemodel"
)

// VisitorAccess is what a signed-out visitor may look at in one published project.
type VisitorAccess struct {
	ProjectID string
	Slug      string
	// Revision changes with every change to the publication, switches included.
	Revision     int64
	Repository   string
	RepositoryID int64
	Visitors     publicsitemodel.Visitors
}

// ReadVisitorAccess reads the current switches. An unpublished, archived or
// unknown project answers exactly like one that does not exist.
func ReadVisitorAccess(ctx context.Context, store *core.Store, slug string) (VisitorAccess, error) {
	out := VisitorAccess{Slug: slug}
	err := publicTx(ctx, store, func(ctx context.Context, tx *sql.Tx) error {
		current, err := currentRecord(ctx, tx, slug)
		if err != nil {
			return err
		}
		out.ProjectID = current.project
		r, found, err := readRecord(ctx, tx, current.project)
		if err != nil || !found {
			return unavailable()
		}
		out.Revision = r.revision
		manifest, err := publicsitemodel.DecodeRetainedManifest([]byte(r.manifest))
		if err != nil {
			return unavailable()
		}
		if manifest.Visitors != nil {
			out.Visitors = *manifest.Visitors
		}
		err = tx.QueryRowContext(ctx, `SELECT p.repository,p.github_repository_id FROM projects p WHERE p.id=? AND NOT EXISTS(SELECT 1 FROM project_archives a WHERE a.project_id=p.id)`, current.project).Scan(&out.Repository, &out.RepositoryID)
		if errors.Is(err, sql.ErrNoRows) {
			return notFound()
		}
		if err != nil {
			return unavailable()
		}
		return nil
	})
	return out, err
}
