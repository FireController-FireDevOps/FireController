package core

// browserRevocationsTable lists the browser sign-ins that Sign out ended.
const browserRevocationsTable = `CREATE TABLE browser_revocations(
 family TEXT PRIMARY KEY,
 expires_at INTEGER NOT NULL
) WITHOUT ROWID`
