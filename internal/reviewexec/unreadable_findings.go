package reviewexec

import (
	"context"
	"database/sql"

	"github.com/FireController-FireDevOps/FireController/internal/adoptionholds"
	"github.com/FireController-FireDevOps/FireController/internal/adoptionholdsmodel"
)

// Findings that other reviews sent to a PR never stop its next review when
// they cannot be read: at worst one more review runs. They do hold the merge,
// because only a person can say whether what was lost has been dealt with.

const (
	recordFindings     = "findings"
	fixFindingsChecked = "findings_checked"
)

// sentFindings is what the readable part of a PR's incoming work says, and the
// hold for the rest.
type sentFindings struct {
	obligations, unassigned, routes int64
	hold                            *RecordHold
}

func readSentFindings(ctx context.Context, tx *sql.Tx, project string, pull int64) (sentFindings, error) {
	var found sentFindings
	facts, err := adoptionholds.ReadFacts(ctx, tx, project, pull)
	obligationsLost, err := damagedRecord(ctx, sourceObligationReadError(err))
	if err != nil {
		return found, err
	}
	found.obligations, found.unassigned = facts.Open-facts.Unassigned, facts.Unassigned
	found.routes, err = pendingIncomingRoutes(ctx, tx, project, pull)
	routesLost, err := damagedRecord(ctx, err)
	if err != nil || !obligationsLost && !routesLost {
		return found, err
	}
	hold := RecordHold{ProjectID: project, PullNumber: pull, Record: recordFindings}
	kept := keptRows{}
	if obligationsLost {
		if found.obligations, found.unassigned, err = readableObligations(ctx, tx, kept, project, pull); err != nil {
			return found, err
		}
	}
	if routesLost {
		if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM review_route_policy_facts f WHERE f.project_id=?1 AND f.target_pull_number=?2 AND f.active=1 AND f.pending=1
 AND NOT EXISTS(SELECT 1 FROM review_route_policy_invalidations i WHERE i.route_id=f.route_id)`, project, pull).Scan(&found.routes); err != nil {
			return found, err
		}
		entries, err := pendingRouteEntries(ctx, tx, project, pull, false)
		if err != nil {
			return found, err
		}
		found.routes += entries
		if err := kept.add(ctx, tx, "review_finding_routes", `project_id=?1 AND id IN (SELECT route_id FROM review_route_policy_invalidations WHERE project_id=?1 AND target_pull_number=?2) ORDER BY id`, project, pull); err != nil {
			return found, err
		}
		if err := kept.add(ctx, tx, "review_route_policy_invalidations", `project_id=? AND target_pull_number=? ORDER BY route_id`, project, pull); err != nil {
			return found, err
		}
	}
	if err := hold.seal(kept); err != nil {
		return found, err
	}
	found.hold = &hold
	return found, nil
}

// readableObligations counts the open ones that can be read and keeps the rest.
func readableObligations(ctx context.Context, tx *sql.Tx, kept keptRows, project string, pull int64) (open, unassigned int64, err error) {
	rows, err := tx.QueryContext(ctx, `SELECT CAST(obligation_id AS TEXT) FROM review_adoption_targets WHERE project_id=? AND pull_number=? ORDER BY obligation_id`, project, pull)
	if err != nil {
		return 0, 0, err
	}
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return 0, 0, err
		}
		ids = append(ids, id)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return 0, 0, err
	}
	for _, id := range ids {
		detail, err := adoptionholds.ReadDetail(ctx, tx, project, id)
		lost, err := damagedRecord(ctx, sourceObligationReadError(err))
		if err != nil {
			return 0, 0, err
		}
		if lost {
			for _, table := range []string{"review_adoption_targets", "review_adoption_obligations", "review_adoption_resolutions"} {
				column := "obligation_id"
				if table == "review_adoption_obligations" {
					column = "id"
				}
				if err := kept.add(ctx, tx, table, `CAST(`+column+` AS TEXT)=? ORDER BY rowid`, id); err != nil {
					return 0, 0, err
				}
			}
			continue
		}
		if detail.Status != "open" {
			continue
		}
		target := int64(-1)
		if detail.Original.Kind == "route" {
			target = adoptionholdsmodel.OriginalRouteTarget(detail.Original)
			if detail.Retarget != nil {
				target = detail.Retarget.TargetPullNumber
			}
		}
		if target == 0 {
			unassigned++
		} else {
			open++
		}
	}
	return open, unassigned, nil
}

// checkedFindings reads a PR's incoming work for the merge decision. Damage
// refuses it with cause until someone has checked the same damaged records.
func checkedFindings(ctx context.Context, tx *sql.Tx, project string, pull int64, cause error) (sentFindings, error) {
	if damaged, err := damagedRecord(ctx, cause); err != nil || !damaged {
		return sentFindings{}, cause
	}
	found, err := readSentFindings(ctx, tx, project, pull)
	if err != nil {
		return sentFindings{}, err
	}
	if found.hold == nil {
		return sentFindings{}, cause
	}
	checked, err := findingsChecked(ctx, tx, *found.hold)
	if err != nil {
		return sentFindings{}, err
	}
	if !checked {
		return sentFindings{}, cause
	}
	return found, nil
}

func findingsChecked(ctx context.Context, tx *sql.Tx, hold RecordHold) (bool, error) {
	var checked bool
	err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM review_record_fixes WHERE project_id=? AND pull_number=? AND record='`+recordFindings+`' AND kept_json=?)`, hold.ProjectID, hold.PullNumber, hold.kept).Scan(&checked)
	return checked, err
}
