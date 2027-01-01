# Browser Session Renewal

## Implementation status

Rolling renewal replaces the fixed daily logout. The API, browser activity owner and reconnect handling are implemented. Focused and packaged proof are recorded below; the installed QA build passed authenticated HTTPS renewal/reload checks. Operational cutover still follows human GUI acceptance.

## Selected behavior

A valid private browser connection can renew its existing session for up to another 30 days without asking for the original API credential. The server caps every renewal at 90 days from sign-in. Switching projects or opening a tab carries the original deadline forward. A visit, returning to a visible page, or explicit keyboard/pointer use counts as activity. A new connection already issues a fresh cookie. The client renews on a successful resume and at most once per five minutes while such activity continues. Quiet SSE traffic, keepalives, background invalidations, timers alone and a hidden tab do not renew it. A visit within the valid window can extend access if the server renews the session. A transient failure does not extend access on its own: a later eligible activity can try again while the session is valid, but once the session expires, login is required. The small renewal throttle means the idle boundary is approximately 30 days since last use.

`POST /api/v1/projects/{project_id}/browser-session/renew` takes exactly `{}` and the existing selector/cookie/instance binding. It requires an exact same-origin Origin, including rejecting a missing Origin, and current read authorization. It returns the existing six identity/capability fields and replaces only that session's cookie. It does not accept a bearer credential, change the selector, create another session, grant a new permission, write a domain record/receipt/event or contact a provider. Private browser metadata retains the returned expiry only after a validated successful response.

The browser validates expiry hints as canonical finite UTC timestamps but does not compare them with the device clock when accepting API responses or saving and restoring public binding metadata. Device clock skew can therefore neither discard an otherwise valid server session nor make an expired or revoked cookie authoritative. The current-session GET and renewal response status remain the server-authorized access boundary; a well-formed future hint does not override denial.

Restoration does not depend exclusively on tab storage. After verification, a bounded durable public-metadata record can restore a matching project selector when the browser recreates a tab without its `sessionStorage`; the [browser guide](browser-guide.md#connect-and-navigate) owns its exact selection and deletion behavior. The existing cookie remains the authority, and renewal still requires its current server validation. A recreated tab therefore does not need a new API credential solely because its metadata was lost.

The renewed encrypted cookie retains the original write and administrator allowances; effective flags still intersect current grants. Cookie security and host binding remain unchanged. Revocation, project changes, mismatched instance/selector, tampering and expiry deny renewal. A later credential promotion cannot broaden the original session. Current authorization is checked again at renewal. Only explicit **Sign out** revokes the browser's sign-ins. Cancelling a connection still clears only the selected cookie.

Renewal uses one bounded finite request, with no overlapping renewals, automatic retry loop or credential persistence. A transient failure preserves the connection and may be tried again on a later activity. A dispatched renewal can set the cookie even when its response body is lost: stored expiry is an informational hint, and explicit resume validates the cookie through the current-session GET before saving the returned expiry. Hint timestamps cannot grant access; an actually expired or revoked cookie still requires login. Terminal authorization/instance failures end access normally; unresolved browser actions stay in the tab for an exact retry after reconnecting ([explicit changes](browser-guide.md#explicit-changes-and-uncertain-results)). Late results from a disconnected/replaced session cannot update its successor's metadata. Successful renewal, or an uncertain dispatched result, retires only the old private message/project transports. Retired responses cannot report terminal expiry against their successor. New transports authorize the current cookie and preserve processed replay cursors; intentional replacement reopens immediately without a disconnected status or retry delay, including when the previous open request is still pending. Real idle/deadline failures retain normal backoff, and owner cancellation ends the watch. Renewal does not reread unrelated archives or acknowledge messages.

### Server-side sign-out and upgrades

Each new sign-in gets a random family ID inside the encrypted cookie. Renewal, project switching and adoption keep that ID. A reused project session keeps its own ID and deadline. Authorization checks the family alongside the credential, including when a stream rechecks access. Sign-in and renewal need no database writes.

Sign out records the families of all validly signed cookies this browser presents to this instance in one transaction before clearing them. A late renewal or project switch cannot make those families usable again. The table stores only family IDs and their absolute deadlines. Sign out prunes expired entries. A separate browser using the same credential keeps its own sign-in. The server cannot identify a family for which the browser sends no cookie.

The upgrade step raises the `oauth` domain to 2: it adds the `browser_revocations` table and records the time as `browser_cutover`. For the next 24 hours, a cookie from before the upgrade still works within its signed lifetime, so nobody is signed out by the upgrade. Its credential and selector determine one family across its old renewals, and its 90 days start at the upgrade. A new database has no such time and accepts no older cookies.

**Going back to a release with the 24-hour limit** makes everyone sign in again: it refuses cookies that last longer. Sign-ins that work now move to 30 days at their next renewal.

**Going back to release 39 or older** requires a compatible database. The older release refuses to start with this schema. Keep the service offline and take a backup before going back.

Restoring the snapshot from before deployment loses all later changes, including sign-outs. The [managed restore](backups.md#inactive-restore) issues a new signing identity and revokes restored credentials, so old cookies cannot work. Restoring a database with its original identity and key can make signed-out cookies work again. In that case, keep access closed until the affected credentials have been revoked or the missing revocations recovered on a compatible release.

To undo only this migration while keeping later work, use the following transaction on an offline copy after checking that the remaining schema matches the older release.

```sql
BEGIN IMMEDIATE;
DROP TABLE browser_revocations;
DELETE FROM metadata WHERE key='browser_cutover';
UPDATE metadata SET value='1' WHERE key='schema:oauth';
COMMIT;
```

The older release rejects new cookies, so anyone using one must sign in again. It ignores revocations and Sign out clears only the browser’s cookies. A saved copy of a pre-upgrade cookie can work again within its original 24 hours, even after Sign out. The old release can renew it. Revoke affected credentials before reopening access if any copies could remain. Upgrading again sets a new cutover time and refuses sessions issued by the previous upgrade.

## Proof boundary

Focused service proof covers unchanged selector/security/initial allowances, current authorization and expiry, strict body/Origin/authentication, project/tab isolation and absence of domain/provider effects. Client proof covers activity admission/throttling, one in-flight request, finite timeout, transient/terminal failure and late-session cancellation. Packaged browser proof exercises valid renewal, preserved connection/reload state, activity admission and terminal missing-cookie handling without relaxing production defaults. Focused authenticated service tests own revoked-credential checks. Focused clock-controlled service tests establish the exact expiry boundary. Deployment and physical-phone observations remain separate.

## Executed validation

The renewal source passed full `make check build`: 280 browser tests, all Go race tests, vet, documentation checks, embedded assets and all three binaries. Focused service checks cover expired/revoked access, exact Origin/body/selector handling, unchanged initial capability ceilings and current grants. Client tests include lost successful Set-Cookie bodies, informational expiry recovery, retired-stream terminal-response isolation and current-generation terminal failure.

Only Chromium's clock advanced across the five-minute client throttle; the daemon retained its ordinary 24-hour clock and defaults. Controlled document visibility proves client admission, not physical-device background lifecycle. Missing-cookie cleanup does not claim elapsed 24-hour expiry or credential revocation. A test navigation race initially filled the project field before the root form remounted; synchronizing that destination and narrowly recognizing its expected authenticated instance 401 corrected the harness without runtime changes. The combined prepared-map integration and installed HTTPS renewal proof are separate checkpoints.

A renewal-retirement regression first failed because both streams waited for the one-second reconnect backoff. Focused tests now prove immediate replay-cursor reuse without false reconnect/closed status, including a pending fetch aborted by renewal. They also preserve ordinary idle backoff, owner cancellation, stale-response isolation and current-stream revocation. TypeScript and all 297 browser tests passed at this correction; canonical browser assets were regenerated. This client proof is separate from the earlier packaged and installed checkpoints.

The clock-skew client regression first failed when valid session receipts were compared against device time; a past-hint metadata test also showed the same local expiry gate. After removing wall-clock admission from API receipt validation and binding save/load/renewal, the full `make browser-check docs-check` passed with 308 browser tests. A follow-up corrected the skew cases to ±10 minutes and ±48 hours and exercised actual mocked device-clock changes while holding server expiry fixed; the focused session/API tests passed (32 tests), TypeScript passed, and documentation checks passed. These tests also verify worker preservation, malformed timestamp rejection, and continued denial on unauthorized current-session GET and renewal responses. The full browser suite was not repeated after the test-only clarification.

The durable-metadata recovery change passed TypeScript and all 670 browser tests. Packaged real-cookie checks explicitly remove tab metadata, reload the private inbox and verify restoration of its original selector and selected worker. The same workload covers transient renewal failure, live credential revocation, independent credentials, cookie eviction and logout; a separate two-project workload checks cross-project isolation, renewal and public views after logout. This proves the metadata-loss recovery boundary, not that a particular physical Safari sign-out was caused by metadata loss; device-side cookie or storage eviction remains a separate diagnostic boundary.

## Proof records

Executed proof, QA and validation records for this contract are in [records/browser-session-renewal.md](records/browser-session-renewal.md).
