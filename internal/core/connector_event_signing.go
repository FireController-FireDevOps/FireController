package core

import (
	"crypto/subtle"
	"encoding/base64"
	"net/http"
	"strings"
	"time"
)

const connectorEventRotationOverlap = 24 * time.Hour

// ConnectorEventPreviousSigningKeyActive applies the same retained overlap
// boundary to signing and to admission of a different key.
func (sub ConnectorEventSubscription) ConnectorEventPreviousSigningKeyActive(now time.Time) bool {
	return sub.PreviousSecret != "" && now.Before(sub.RotatedAt.Add(connectorEventRotationOverlap))
}

func applyConnectorEventSigningRefresh(sub *ConnectorEventSubscription, current ConnectorEventSubscription, now time.Time) error {
	sub.PreviousSecret, sub.RotatedAt = current.PreviousSecret, current.RotatedAt
	if current.Secret == sub.Secret || sameConnectorEventSigningKey(current.Secret, sub.Secret) {
		sub.Secret = current.Secret
		return nil
	}
	if current.ConnectorEventPreviousSigningKeyActive(now) {
		retry := current.RotatedAt.Add(connectorEventRotationOverlap).UTC().Format(time.RFC3339Nano)
		return &Error{
			Code:    "event_signing_overlap_active",
			Message: "The previous webhook key is still active. Retry a key change at " + retry + ", or renew with the current key.",
			Status:  http.StatusConflict,
			Details: map[string]any{"retry_at": retry},
		}
	}
	sub.PreviousSecret, sub.RotatedAt = current.Secret, now.UTC()
	return nil
}

func sameConnectorEventSigningKey(previous, next string) bool {
	decode := func(secret string) ([]byte, bool) {
		encoded, ok := strings.CutPrefix(secret, "whsec_")
		if !ok {
			return nil, false
		}
		key, err := base64.StdEncoding.DecodeString(encoded)
		return key, err == nil && len(key) >= 24 && len(key) <= 64
	}
	a, ok := decode(previous)
	if !ok {
		return false
	}
	b, ok := decode(next)
	return ok && subtle.ConstantTimeCompare(a, b) == 1
}
