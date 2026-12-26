package core

// TrackingMilestoneOrderExpression is shared by storage and list pagination.
const TrackingMilestoneOrderExpression = "COALESCE(json_extract(record_json,'$.position'),0)"

const TrackingMilestonesOrderSQL = `CREATE INDEX tracking_milestones_order ON tracking_milestones(project_id,` + TrackingMilestoneOrderExpression + `,key)`
const TrackingMilestonesStateOrderSQL = `CREATE INDEX tracking_milestones_state_order ON tracking_milestones(project_id,state,` + TrackingMilestoneOrderExpression + `,key)`
const TrackingItemLinksPRTargetSQL = `CREATE INDEX tracking_item_links_pr_target ON tracking_item_links(project_id,target_ref COLLATE NOCASE,item_key) WHERE target_type='pr'`
