package core

// Retained watches are explicit, finite, private coordination records. A new
// instance can restore them for storage fidelity but cannot read or settle them.
const namedCIWatchSchema = `CREATE TABLE IF NOT EXISTS named_ci_watches(
 id TEXT PRIMARY KEY,
 instance_id TEXT NOT NULL,
 project_id TEXT NOT NULL,
 worker_id TEXT NOT NULL,
 credential_id TEXT NOT NULL REFERENCES credentials(id) ON DELETE CASCADE,
 identity_json TEXT NOT NULL CHECK(length(CAST(identity_json AS BLOB)) BETWEEN 2 AND 4096),
 expires_at TEXT NOT NULL,
 settled_at TEXT,
 FOREIGN KEY(project_id,worker_id) REFERENCES workers(project_id,id) ON DELETE CASCADE
)`

const namedCIWatchPendingIndex = `CREATE INDEX IF NOT EXISTS named_ci_watch_pending ON named_ci_watches(instance_id,expires_at,id) WHERE settled_at IS NULL`
