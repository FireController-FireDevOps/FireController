package core

import (
	"context"
	"database/sql"
	"errors"
	"strconv"
)

const OAuthDomain = "oauth"
const RemoteSchemaVersion = 1 // OAuth only
const ConnectorEventsSchemaVersion = 2

var oauthSchema = []SchemaObject{
	{Type: "table", Name: "oauth_clients", Table: "oauth_clients", SQL: `CREATE TABLE oauth_clients(client_id TEXT PRIMARY KEY,secret_sha256 TEXT NOT NULL,auth_method TEXT NOT NULL CHECK(auth_method IN('none','client_secret_post','client_secret_basic')),client_name TEXT NOT NULL,redirect_uris_json TEXT NOT NULL,created_at TEXT NOT NULL)`},
	{Type: "table", Name: "oauth_grants", Table: "oauth_grants", SQL: `CREATE TABLE oauth_grants(id TEXT PRIMARY KEY,client_id TEXT NOT NULL REFERENCES oauth_clients(client_id),credential_id TEXT NOT NULL UNIQUE REFERENCES credentials(id),refresh_sha256 TEXT NOT NULL UNIQUE,previous_refresh_sha256 TEXT NOT NULL,rotated_at TEXT NOT NULL,refresh_expires_at TEXT NOT NULL,created_at TEXT NOT NULL,last_used_at TEXT NOT NULL,revoked INTEGER NOT NULL CHECK(revoked IN(0,1)))`},
	{Type: "table", Name: "oauth_access_tokens", Table: "oauth_access_tokens", SQL: `CREATE TABLE oauth_access_tokens(token_sha256 TEXT PRIMARY KEY,grant_id TEXT NOT NULL REFERENCES oauth_grants(id),expires_at TEXT NOT NULL)`},
	{Type: "index", Name: "oauth_grants_previous", Table: "oauth_grants", SQL: `CREATE INDEX oauth_grants_previous ON oauth_grants(previous_refresh_sha256)`},
	{Type: "index", Name: "oauth_access_expiry", Table: "oauth_access_tokens", SQL: `CREATE INDEX oauth_access_expiry ON oauth_access_tokens(expires_at)`},
}

var connectorEventsSchema = []SchemaObject{
	{Type: "table", Name: "connector_event_subscriptions", Table: "connector_event_subscriptions", SQL: `CREATE TABLE connector_event_subscriptions(
 id TEXT PRIMARY KEY,
 creation_id TEXT NOT NULL UNIQUE CHECK (creation_id <> ''),
 credential_id TEXT NOT NULL REFERENCES credentials(id),
 project_id TEXT NOT NULL,
 worker_id TEXT NOT NULL,
 event_name TEXT NOT NULL,
 arguments_json TEXT NOT NULL,
 callback_url TEXT NOT NULL,
 secret TEXT NOT NULL,
 previous_secret TEXT NOT NULL,
 rotated_at TEXT NOT NULL,
 expires_at TEXT NOT NULL,
 after_sequence INTEGER NOT NULL CHECK (after_sequence >= 0),
 created_at TEXT NOT NULL,
 updated_at TEXT NOT NULL,
 last_reminder_at TEXT NOT NULL DEFAULT '',
 delivery_revision INTEGER NOT NULL DEFAULT 1 CHECK (delivery_revision >= 1),
 pending_id TEXT NOT NULL DEFAULT '',
 pending_body TEXT NOT NULL DEFAULT '',
 pending_through INTEGER NOT NULL DEFAULT 0,
 pending_attempts INTEGER NOT NULL DEFAULT 0,
 pending_next_at TEXT NOT NULL DEFAULT '',
 CHECK ((pending_id='' AND pending_body='' AND pending_through=0 AND pending_attempts=0 AND pending_next_at='')
    OR (length(pending_id) BETWEEN 1 AND 256
      AND length(CAST(pending_body AS BLOB)) BETWEEN 1 AND 65536 AND json_valid(pending_body)
      AND pending_through > after_sequence AND pending_attempts BETWEEN 0 AND 5
      AND ((pending_attempts=0 AND pending_next_at='') OR (pending_attempts>0 AND pending_next_at<>'')))),
 FOREIGN KEY (project_id,worker_id) REFERENCES workers(project_id,id)
)`},
	{Type: "index", Name: "connector_event_subscriptions_credential", Table: "connector_event_subscriptions", SQL: `CREATE INDEX connector_event_subscriptions_credential ON connector_event_subscriptions(credential_id)`},
}

func remoteSchemaMatch(stored, authored string) bool { return stored == authored }

func (s *Store) EnsureOAuthSchema(ctx context.Context) error {
	return s.EnsureCurrentSchema(ctx, OAuthDomain, RemoteSchemaVersion, oauthSchema, remoteSchemaMatch, nil)
}

func (s *Store) EnsureConnectorEventsSchema(ctx context.Context) error {
	return s.EnsureCurrentSchema(ctx, ConnectorEventsDomain, ConnectorEventsSchemaVersion, connectorEventsSchema, remoteSchemaMatch, nil)
}

// OAuthSchemaInstalled distinguishes an entirely absent optional domain from
// an invalid or unavailable installed one, in the caller's read snapshot.
func OAuthSchemaInstalled(ctx context.Context, q querier) (bool, error) {
	var current bool
	err := q.QueryRowContext(ctx, `SELECT typeof(value)='text' AND value=? FROM metadata WHERE key=?`,
		strconv.Itoa(RemoteSchemaVersion), "schema:"+OAuthDomain).Scan(&current)
	if errors.Is(err, sql.ErrNoRows) {
		return false, ValidateOAuthCatalog(ctx, q, false)
	}
	if err != nil {
		return false, storageError(err)
	}
	if !current {
		return false, Fail("schema_invalid", "The OAuth schema version is not current.", 500)
	}
	if err := ValidateOAuthSchema(ctx, q); err != nil {
		return false, err
	}
	return true, nil
}

func ValidateOAuthSchema(ctx context.Context, q querier) error {
	return ValidateSchemaObjects(ctx, q, OAuthDomain, oauthSchema, remoteSchemaMatch)
}

func ValidateConnectorEventsSchema(ctx context.Context, q querier) error {
	return ValidateSchemaObjects(ctx, q, ConnectorEventsDomain, connectorEventsSchema, remoteSchemaMatch)
}

// ValidateOAuthCatalog checks the exact current domain or a genuinely absent one.
func ValidateOAuthCatalog(ctx context.Context, q querier, installed bool) error {
	if !installed {
		return validateAbsentRemoteSchema(ctx, q, "OAuth", oauthSchema)
	}
	return ValidateOAuthSchema(ctx, q)
}

// ValidateConnectorEventsCatalog checks the exact current domain or a genuinely absent one.
func ValidateConnectorEventsCatalog(ctx context.Context, q querier, installed bool) error {
	if !installed {
		return validateAbsentRemoteSchema(ctx, q, "connector events", connectorEventsSchema)
	}
	return ValidateConnectorEventsSchema(ctx, q)
}

func validateAbsentRemoteSchema(ctx context.Context, q querier, domain string, objects []SchemaObject) error {
	for _, object := range objects {
		var present bool
		if err := q.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM sqlite_schema WHERE name=? COLLATE NOCASE)", object.Name).Scan(&present); err != nil {
			return storageError(err)
		}
		if present {
			return Fail("schema_invalid", "The unstamped "+domain+" schema already has storage objects.", 500)
		}
	}
	return nil
}
