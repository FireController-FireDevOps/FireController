package core

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"time"
)

// nativeBearerIdentity is a request-local pin, not a new credential. The
// digest and token classification input stay private to the admitted scope.
type nativeBearerIdentity struct {
	digest, credentialID, principalID, grantID string
	checkOAuth                                 bool
}

type nativeBearerCandidate struct {
	credential  bearerCredential
	grantID     string
	found, live bool
}

func resolveNativeBearer(ctx context.Context, q querier, digest string, checkOAuth bool) (bearerCredential, nativeBearerIdentity, error) {
	if db, ok := q.(*sql.DB); ok {
		tx, err := db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
		if err != nil {
			return bearerCredential{}, nativeBearerIdentity{}, storageError(err)
		}
		defer tx.Rollback()
		return resolveNativeBearer(ctx, tx, digest, checkOAuth)
	}
	var static, delegated nativeBearerCandidate
	err := q.QueryRowContext(ctx, `SELECT c.id,c.principal_id,c.is_admin,
		EXISTS(SELECT 1 FROM connector_credentials b WHERE b.credential_id=c.id),c.revoked=0
		FROM credentials c WHERE c.token_sha256=?`, digest).Scan(
		&static.credential.id, &static.credential.principal, &static.credential.admin, &static.credential.connector, &static.live,
	)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return bearerCredential{}, nativeBearerIdentity{}, storageError(err)
	}
	static.found = err == nil

	if checkOAuth {
		installed, err := OAuthSchemaInstalled(ctx, q)
		if err != nil {
			return bearerCredential{}, nativeBearerIdentity{}, err
		}
		if installed {
			err := q.QueryRowContext(ctx, `SELECT coalesce(c.id,''),coalesce(c.principal_id,''),a.grant_id,
				coalesce(c.revoked=0 AND c.is_admin=0 AND g.revoked=0 AND a.expires_at>?
					AND EXISTS(SELECT 1 FROM connector_credentials b WHERE b.credential_id=c.id),0)
				FROM oauth_access_tokens a
				LEFT JOIN oauth_grants g ON g.id=a.grant_id
				LEFT JOIN credentials c ON c.id=g.credential_id
				WHERE a.token_sha256=?`, ReceiptTimestamp(time.Now()), digest).Scan(
				&delegated.credential.id, &delegated.credential.principal, &delegated.grantID, &delegated.live,
			)
			if err != nil && !errors.Is(err, sql.ErrNoRows) {
				return bearerCredential{}, nativeBearerIdentity{}, storageError(err)
			}
			delegated.found = err == nil
			delegated.credential.connector = true
		}
	}
	// Do not switch identity flavor if the other record is revoked, expired,
	// corrupt, or disagrees with its grant. Only true absence is absence.
	candidate := static
	if delegated.found {
		if static.found {
			return bearerCredential{}, nativeBearerIdentity{}, invalidBearer()
		}
		candidate = delegated
	}
	if !candidate.found || !candidate.live {
		return bearerCredential{}, nativeBearerIdentity{}, invalidBearer()
	}
	return candidate.credential, nativeBearerIdentity{
		digest: digest, credentialID: candidate.credential.id, principalID: candidate.credential.principal,
		grantID: candidate.grantID, checkOAuth: checkOAuth,
	}, nil
}

// credentialForScope revalidates the exact native bearer in the transaction.
// Existing sealed browser claims and internally bound automation scopes use
// their original static digest contract, not the native bearer resolver.
func credentialForScope(ctx context.Context, q querier, scope Scope) (bearerCredential, error) {
	if scope.nativeBearer == nil {
		return currentCredential(ctx, q, scope.tokenHash)
	}
	expected := *scope.nativeBearer
	actual, pin, err := resolveNativeBearer(ctx, q, expected.digest, expected.checkOAuth)
	if err != nil {
		return bearerCredential{}, err
	}
	if pin != expected {
		return bearerCredential{}, invalidBearer()
	}
	return actual, nil
}

// connectorIdentityHeader is only a compare precondition for a native
// request. It is not an authentication method or token accepted on its own.
const connectorIdentityHeader = "X-FC-Expected-Connector"

func (s *Store) connectorIdentity(pin nativeBearerIdentity) string {
	mac := hmac.New(sha256.New, s.signingKey)
	_, _ = mac.Write([]byte("firecontroller/connector-identity/v1\x00"))
	values, _ := json.Marshal([]string{s.instanceID, pin.digest, pin.credentialID, pin.principalID, pin.grantID})
	_, _ = mac.Write(values)
	return hex.EncodeToString(mac.Sum(nil))
}

func (s *Store) matchesConnectorIdentity(pin nativeBearerIdentity, expected string) bool {
	return len(expected) == 2*sha256.Size && hmac.Equal([]byte(expected), []byte(s.connectorIdentity(pin)))
}
