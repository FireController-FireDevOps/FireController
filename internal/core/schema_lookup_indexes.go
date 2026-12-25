package core

// jobChangesRecentIndexSQL lets the What changed feed seek the entries of its
// days, and those with an unreadable date, instead of reading every stored one.
// The reader repeats the unixepoch expression, or SQLite doesn't use the index.
const jobChangesRecentIndexSQL = `CREATE INDEX job_change_entries_recent ON job_change_entries(project_id,unixepoch(original_at))`

// JobChangesRecentStep upgrades jobs v24 to v25. Remove it after it is live.
var JobChangesRecentStep = []string{jobChangesRecentIndexSQL}

// importRevisionIndexSQL answers "which jobs did this import make" from the
// index alone, without reading the project's other imports.
const importRevisionIndexSQL = `CREATE INDEX coordination_import_records_revision ON coordination_import_records(project_id,import_revision,job_id)`

// ImportRevisionStep upgrades coordination_import v2 to v3. Remove it after it
// is live.
var ImportRevisionStep = []string{importRevisionIndexSQL}
