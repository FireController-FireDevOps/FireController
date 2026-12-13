package core

import "context"

// RetainedOAuthAccessDigestExists checks the other credential domain before
// writing a static credential. Revoked/expired tokens still count if retained.
// A genuinely absent OAuth catalog is allowed; invalid or unavailable is not.
func RetainedOAuthAccessDigestExists(ctx context.Context, q querier, digest string) (bool, error) {
	installed, err := OAuthSchemaInstalled(ctx, q)
	if err != nil || !installed {
		return false, err
	}
	return retainedOAuthAccessDigestExists(ctx, q, digest)
}

func retainedOAuthAccessDigestExists(ctx context.Context, q querier, digest string) (bool, error) {
	var exists bool
	if err := q.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM oauth_access_tokens WHERE token_sha256=?)", digest).Scan(&exists); err != nil {
		return false, storageError(err)
	}
	return exists, nil
}

func checkOAuthAccessDigestForIssue(ctx context.Context, q querier, digest string) error {
	installed, err := OAuthSchemaInstalled(ctx, q)
	if err != nil {
		return err
	}
	if !installed {
		return Fail("schema_invalid", "The OAuth schema is not installed.", 500)
	}
	var exists bool
	if err := q.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM credentials WHERE token_sha256=?)", digest).Scan(&exists); err != nil {
		return storageError(err)
	}
	if exists {
		return oauthCredentialDigestConflict()
	}
	return nil
}

func oauthCredentialDigestConflict() error {
	return Fail("internal_error", "Could not issue a distinct OAuth credential.", 500)
}
