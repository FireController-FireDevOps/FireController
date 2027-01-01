package core

// The trigger covers personal, connector and OAuth issuance. Existing logins
// get a row on first use, with no invented creation time.
const credentialDatesTable = `CREATE TABLE credential_dates(credential_id TEXT PRIMARY KEY REFERENCES credentials(id) ON DELETE CASCADE,created_at TEXT NOT NULL DEFAULT '',last_used_at TEXT NOT NULL DEFAULT '')`
const credentialCreatedTrigger = `CREATE TRIGGER credential_created AFTER INSERT ON credentials BEGIN
 INSERT INTO credential_dates(credential_id,created_at) VALUES(NEW.id,strftime('%Y-%m-%dT%H:%M:%fZ','now'));
END`
