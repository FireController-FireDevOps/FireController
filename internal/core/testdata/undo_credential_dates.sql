-- Offline only, with sqlite3 -bail. See docs/releases.md.
BEGIN EXCLUSIVE;
CREATE TEMP TABLE expected_version (v TEXT NOT NULL CHECK(v='2'));
INSERT INTO expected_version VALUES((SELECT value FROM metadata WHERE key='schema:credential_labels'));
DROP TABLE expected_version;
DROP TRIGGER credential_created;
DROP TABLE credential_dates;
UPDATE metadata SET value='1' WHERE key='schema:credential_labels';
COMMIT;
