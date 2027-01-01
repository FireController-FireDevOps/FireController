# Browser Session Renewal

## Selected behavior

A browser sign-in lasts for 30 days without use and at most 90 days from sign-in. Renewal moves the idle expiry forward without changing the original 90-day deadline. Switching projects retains both limits.

`POST /api/v1/projects/{project_id}/browser-session/renew` takes exactly `{}` and the existing selector/cookie/instance binding. It requires an exact same-origin Origin, including rejecting a missing Origin, and current read authorization. It returns the existing six identity/capability fields and replaces only that session's cookie. It does not accept a bearer credential, change the selector, create another session, grant a new permission, write a domain record/receipt/event or contact a provider.

The browser validates the current session when resuming. It checks the device clock both when loading a stored binding and when saving a new one. A clock ahead of the server-issued expiry can therefore reject a stored binding or prevent a fresh connection even when the server would accept that session. The current-session GET and renewal response status remain the server-authorized access boundary.

The [browser guide](browser-guide.md#connect-and-navigate) documents the per-tab binding and disconnect behavior.

The renewed encrypted cookie retains the original write and administrator allowances; effective flags still intersect current grants. Cookie security and host binding remain unchanged. Revocation, project changes, mismatched instance/selector, tampering and expiry deny renewal. A later credential promotion cannot broaden the original session. Current authorization is checked again at renewal. Leaving one project can clear its selector. Explicit sign-out ends every sign-in presented by the browser on the server before clearing cookies. A late renewal stays revoked. A different browser remains signed in.

## Proof boundary

Verify unchanged selector, security, initial capability ceilings, current authorization and absolute expiry; strict body, Origin and authentication; project/tab isolation and absence of domain/provider effects. Deployment and physical-phone observations require separate evidence.

## Browser activity

The installed browser attempts renewal after visible interaction, at most once per five minutes per project connection. Idle time alone never schedules renewal. Cookie replacement is serialized with sign-in, switching and logout through the existing origin-wide Web Lock. A successful renewal updates the effective capability flags and reopens the live event connections from their processed cursors without remounting views or discarding pending action context. A lost response can reopen the streams using the current cookie; the original signed deadline remains authoritative.

Missing tab metadata on reload or browser history restoration may be rehydrated from a bounded exact-project local record. Recovery also requires the original history entry’s matching public instance/project/session marker, so a newer same-project selector from another tab cannot be adopted accidentally. Deliberately new tabs still establish independent selectors; they do not automatically attach to another tab’s cookie. A stable handle is only a metadata candidate: resolve the connection using the exact retained project ID and require the current server to verify that handle before displaying the selected route. Never resume through an unverified alias or credential. The current-session GET must verify the exact instance, project and session before rendering private data. Expired and malformed records are not restored, and retiring one selector cannot erase a newer same-project recovery record.
