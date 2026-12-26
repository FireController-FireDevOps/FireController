package client

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"net/http"
	"net/url"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/clientbundlemodel"
)

const clientBundleBudget = 15 * time.Minute

// ClientBundles reads which client bundles the service offers.
func (c *Client) ClientBundles(ctx context.Context) (clientbundlemodel.Manifest, error) {
	var manifest clientbundlemodel.Manifest
	if err := c.get(ctx, []string{"api", "v1", "client-bundles"}, nil, false, &manifest); err != nil {
		return clientbundlemodel.Manifest{}, err
	}
	if manifest.Validate() != nil {
		return clientbundlemodel.Manifest{}, invalidResponse()
	}
	return manifest, nil
}

// DownloadClientBundle writes one offered bundle to w and fails unless exactly
// the bytes the manifest names arrived. A failed download leaves w unusable.
func (c *Client) DownloadClientBundle(ctx context.Context, bundle clientbundlemodel.Bundle, w io.Writer) error {
	if (clientbundlemodel.Manifest{SourceRevision: "0000000000000000000000000000000000000000", Bundles: []clientbundlemodel.Bundle{bundle}}).Validate() != nil {
		return validation()
	}
	ctx, cancel := context.WithTimeout(ctx, clientBundleBudget)
	defer cancel()
	target, err := url.JoinPath(c.base.String(), "api", "v1", "client-bundles", bundle.Platform, bundle.SHA256)
	if err != nil {
		return validation()
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		return validation()
	}
	request.Header.Set("Authorization", "Bearer "+c.token)
	request.Header.Set("X-FC-Instance", c.identity.InstanceID)
	// The ordinary client bounds a whole response to seconds; this one is only
	// bounded by the budget above.
	download := &http.Client{Transport: c.transport, CheckRedirect: c.http.CheckRedirect}
	response, err := download.Do(request)
	if err != nil {
		if expired := requestContextError(ctx, err); expired != nil {
			return contextError(expired)
		}
		if tlsVerificationFailure(err) {
			return fail("tls_verification_failed", "The service certificate could not be verified.", "Check the configured service address and its certificate.", 0)
		}
		return fail("connection_failed", "The client bundle download could not be started.", "Retry when the service is reachable.", 0)
	}
	defer response.Body.Close()
	if response.StatusCode == http.StatusUnauthorized || response.StatusCode == http.StatusForbidden {
		// Preserve a bounded ordinary service refusal, including its safe
		// request identity. An unreadable/malformed auth refusal still has
		// an authoritative HTTP status, not a missing bundle.
		data, readErr := io.ReadAll(io.LimitReader(response.Body, (64<<10)+1))
		if readErr != nil {
			if cause := requestContextError(ctx, readErr); cause != nil {
				return contextError(cause)
			}
		} else if refusal, valid := c.serviceError(data, response.StatusCode); valid {
			return refusal
		}
		code := "forbidden"
		if response.StatusCode == http.StatusUnauthorized {
			code = "unauthorized"
		}
		return fail(code, "The service refused this scoped request.", "Check the selected instance, project, worker and current access.", response.StatusCode)
	}
	if response.StatusCode != http.StatusOK {
		return fail("client_bundle_unavailable", "The service did not provide the client bundle.", "Read the offered bundles again; a deploy may have replaced them.", response.StatusCode)
	}
	digest := sha256.New()
	written, err := io.Copy(io.MultiWriter(w, digest), io.LimitReader(response.Body, bundle.Bytes+1))
	if err != nil {
		if expired := requestContextError(ctx, err); expired != nil {
			return contextError(expired)
		}
		if errors.Is(err, io.ErrUnexpectedEOF) {
			return fail("connection_failed", "The client bundle download ended early.", "Retry when the service is reachable.", 0)
		}
		return err
	}
	if written != bundle.Bytes || hex.EncodeToString(digest.Sum(nil)) != bundle.SHA256 {
		return fail("client_bundle_mismatch", "The downloaded client bundle does not match its published SHA-256.", "Nothing was installed. Retry; if it repeats, report it to the controller's operator.", 0)
	}
	return nil
}
