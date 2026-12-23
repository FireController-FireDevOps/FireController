# Browser Session Renewal

## Selected behavior

A valid private browser connection can renew its existing selected cookie through the explicit API without asking for the original API credential, but renewal retains the original signed expiry. A new connection issues a fresh cookie. At the original absolute deadline, the user must reconnect. See the [browser session API](local-api.md).

`POST /api/v1/projects/{project_id}/browser-session/renew` takes exactly `{}` and the existing selector/cookie/instance binding. It requires an exact same-origin Origin, including rejecting a missing Origin, and current read authorization. It returns the existing six identity/capability fields and replaces only that session's cookie. It does not accept a bearer credential, change the selector, create another session, grant a new permission, write a domain record/receipt/event or contact a provider.

The browser validates the current session when resuming. It checks the device clock both when loading a stored binding and when saving a new one. A clock ahead of the server-issued expiry can therefore reject a stored binding or prevent a fresh connection even when the server would accept that session. The current-session GET and renewal response status remain the server-authorized access boundary.

The [browser guide](browser-guide.md#connect-and-navigate) documents the per-tab binding and disconnect behavior.

The renewed encrypted cookie retains the original write and administrator allowances; effective flags still intersect current grants. Cookie security and host binding remain unchanged. Revocation, project changes, mismatched instance/selector, tampering and expiry deny renewal. A later credential promotion cannot broaden the original session. Current authorization is checked again at renewal. Logout expires the selected cookie as before.


## Proof boundary

Verify unchanged selector, security, initial capability ceilings, current authorization and absolute expiry; strict body, Origin and authentication; project/tab isolation and absence of domain/provider effects. Deployment and physical-phone observations require separate evidence.
