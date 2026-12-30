package reviewexec

import (
	"context"
	"database/sql"
	"slices"

	"github.com/FireController-FireDevOps/FireController/internal/core"
	"github.com/FireController-FireDevOps/FireController/internal/reviewprovider"
)

// workingShapeReader is the GitHub read behind a suggested way of working.
type workingShapeReader interface {
	ReadWorkingShape(context.Context, int64) (reviewprovider.WorkingShape, error)
}

// SetWorkingShapeReader binds one capability's GitHub reader before the HTTP
// service starts.
func (e *Engine) SetWorkingShapeReader(capability string, reader workingShapeReader) {
	if e.workingShapes == nil {
		e.workingShapes = make(map[string]workingShapeReader)
	}
	e.workingShapes[capability] = reader
}

// ReviewSetup says how a project's PR reviews are, or could be, set up. An
// empty CapabilityID means only an operator can set them up.
type ReviewSetup struct {
	Configured   bool
	CapabilityID string
	Channels     []string
	RepositoryID int64
}

// ReviewSetup reads a project's review setup. Without one, it offers the only
// capability project managers may pick, if there is exactly one.
func (e *Engine) ReviewSetup(ctx context.Context, tx *sql.Tx, project string) (ReviewSetup, error) {
	var setup ReviewSetup
	if err := tx.QueryRowContext(ctx, `SELECT github_repository_id FROM projects WHERE id=?`, project).Scan(&setup.RepositoryID); err != nil {
		return ReviewSetup{}, err
	}
	c, _, err := readConfiguration(ctx, tx, project)
	if err == nil {
		setup.Configured, setup.CapabilityID, setup.Channels = true, c.CapabilityID, slices.Sorted(slices.Values(c.Channels))
		return setup, nil
	}
	if !hasCode(err, "reviews_unconfigured") {
		return ReviewSetup{}, err
	}
	for id := range e.managerSelectable {
		if len(e.managerSelectable) == 1 && len(e.capabilities[id].Channels) > 0 {
			setup.CapabilityID, setup.Channels = id, slices.Clone(e.capabilities[id].Channels)
		}
	}
	return setup, nil
}

// SetUpReviews gives a project without reviews the capability ReviewSetup
// offered, with an empty queue. The caller's settings follow in the same
// transaction.
func (e *Engine) SetUpReviews(ctx context.Context, tx *sql.Tx, scope core.Scope, setup ReviewSetup) error {
	if err := e.authorizeCapability(ctx, tx, scope, setup.CapabilityID); err != nil {
		return err
	}
	revision := int64(0)
	c := Configuration{ExpectedRevision: &revision, CapabilityID: setup.CapabilityID, Mode: "independent", Queue: []int64{}, Channels: setup.Channels}
	if err := e.validateConfiguration(c); err != nil {
		return err
	}
	_, err := e.persistConfiguration(ctx, tx, scope, Configuration{}, c, revision, 0, nil)
	return err
}

// WorkingShape reads how the project's repository is worked on, from GitHub.
func (e *Engine) WorkingShape(ctx context.Context, setup ReviewSetup) (reviewprovider.WorkingShape, error) {
	reader := e.workingShapes[setup.CapabilityID]
	if reader == nil || setup.RepositoryID <= 0 {
		return reviewprovider.WorkingShape{}, core.Fail("provider_unavailable", "This project's repository can't be read here.", 503)
	}
	return reader.ReadWorkingShape(ctx, setup.RepositoryID)
}
