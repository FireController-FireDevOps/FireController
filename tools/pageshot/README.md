# Page pictures

**In short:** one command opens a FireController page as a real browser would and saves a picture of it, using a sign-in that can only look. Use it to check a live private page.

```sh
npm --prefix webapp ci   # once per checkout
(cd webapp && npx --no-install playwright install chromium)
node tools/pageshot/pageshot.mjs reviews --size phone
node tools/pageshot/pageshot.mjs jobs/JOB_ID --full
node tools/pageshot/pageshot.mjs settings --scroll-to 'Appearance'
node tools/pageshot/pageshot.mjs delivery --project other-project
```

It prints one line of JSON: the picture, a text file with the page's visible words, whether the page finished loading (`state`), whether more page continues below the picture (`cut_off`) and any requests the page made that failed. Open the picture to check the layout; read the text file to check wording. The picture and text are separate, bounded browser observations of the same settled main-frame route. Matching text and layout before and after the picture detects ordinary changes, not every transient update; this is not an atomic renderer or application snapshot. `--help` lists the options.

Agents connected to a controller that has page pictures turned on can instead call the [`page_picture` tool](../../docs/page-pictures.md). `capture.mjs` takes the picture for both; `service.mjs` is the browser service behind the tool.

## Local copies

`--base-url http://127.0.0.1:PORT` takes the picture from a site served on this computer instead, such as a static demo. It reads no profile, sends no key and does not sign in, and it refuses any address that is not this computer. Give the full page path, or name the project with `--project`.

## What it can and cannot see

- The server enforces view-only. The key has `read` permission alone, so the server refuses every change made with it or with a browser session opened from it. The command requests a read-only session for the selected project and refuses any reply that allows changes.
- A view-only visitor is not shown the controls for making changes, such as review scheduling and round buttons, or the manager-only parts of Settings. Settings itself is shown without anything to save. Check the rest on a local build.
- Pictures use the Inter font. People whose device lacks Inter see their own system font, so exact text widths can differ.

## Keeping it private

Pictures go to `~/.local/state/firecontroller/page-shots`, readable only by you, and the newest 100 are kept. Files whose modification times are within ten minutes of the current PC clock are also kept, even when that temporarily exceeds 100 pictures. A larger clock correction can remove another newly saved scratch capture before its command reports it; take the picture again if its files are missing. This grace period is not a cross-process reservation. The command refuses an output folder inside a Git checkout. Never add a picture of a private page to a commit, a PR or a public page.

The key stays in its own file. It is sent only to the profile's server, is never given to the page and is never printed.

## Setting up the key

A project manager does this once per computer. Put a new random secret in an owner-only file, register it with `fc credentials grant --credential-file FILE --permission read --key KEY`, and use the supported [adding an existing login or connector](../../docs/project-lifecycle.md#adding-an-existing-login-or-connector) procedure for additional project access. Never use a person's own login.

Then write `~/.config/firecontroller/page-shot/profiles.json`, also owner-only:

```json
{
  "version": 1,
  "profiles": {
    "page-shot": {
      "server_url": "https://controller.example.net",
      "instance_id": "INSTANCE_ID",
      "project_id": "PROJECT_ID",
      "credential_file": "viewer.token"
    }
  }
}
```

`TestPackagedPageShot` in `tools/packagedsmoke` runs the command against a built server, as part of `make browser-smoke`. `TestPackagedPagePictures` and `TestPagePictureServiceIsolation` do the same for the browser service.

An aborted API read lasting at least five seconds is reported as `long_abort`. Chromium cannot distinguish a deadline from a late cancellation. Short cancellations and stream shutdowns stay out of the failure list.

## Measuring website traffic

The meter counts revalidations as network requests with no transferred body. Stream measurements track encoded bytes received and decoded bytes separately.

On this stack Jobs is the start page. There is no separate Project tab yet.
The disposable fixture commands below require the later `TestWebsiteTraffic`
harness on develop. Running the test filter here will select no tests.

Run one browser at a time through the shared queue. Start with a built daemon
containing the web app. On Linux, from the checkout root, these commands run
the disposable fixture and compare server time and allocations.

```sh
FC_TRAFFIC_FCD="$PWD/bin/fcd" FC_TRAFFIC_REPLAY=1 heavy --small go test -tags=packaged_smoke -run '^TestWebsiteTraffic$' -count=1 -timeout=16m -v ./tools/packagedsmoke
FC_TRAFFIC_COST=1 heavy --small go test -run '^TestWebsiteTraffic.*Cost$|^TestProjectLatestActive$' -count=1 -v ./internal/jobs ./internal/reviews ./internal/reviewexec
heavy --small go test -run '^$' -bench BenchmarkViewRevalidation -benchmem ./internal/core
```

The fixture creates synthetic jobs and a long PR history. Set
`FC_TRAFFIC_PICTURES` to a private directory outside the checkout to capture
the fixture. Replay advances browser timers for two ten-minute windows. The
first has keepalives, the second has an observation or activity notification
every 30 seconds. Each observation publishes a fresh snapshot of the same PRs to the
disposable daemon. Browser requests go through the real handlers. The fixture's
own writes and simulated event frames are excluded. This measures polling and
refreshes with changed snapshots but no new findings or provider activity.

For a live sample, use the read-only page-shot profile above. Substitute a
current PR with review history for 123. The live run never opens editing
controls. The second command observes one event stream for ten minutes.

```sh
heavy --small node tools/pageshot/traffic.mjs --live 123
node tools/pageshot/traffic-events.mjs --live
```

Each JSON line from the browser gives counts by category and API path.
Triples are network requests, encoded body bytes and decoded body bytes.
The build check is counted separately from the HTML document. Headers and
responses served from memory or disk are excluded. Stream
counts are connections opened and payload bytes seen by Chromium, measured
separately from completed reads. Missing categories mean zero. Fields are
sums of serialized values for selected keys across the page, excluding key
names. These overlap the totals. Check the errors array before using a row.
The separate `transportFailures` count reports same-origin API reads that
failed before a usable response. It excludes streams and ambiguous browser
cancellations, and emits no request paths or browser error strings. This is
additional measurement information, not a readiness or trial decision.

First visits use fresh contexts with a session cookie, return visits reload
in place and navigation uses one running tab. To resume cold and return reads
from a particular page, set `FC_TRAFFIC_FROM=queue` or another page name.
Resume at `pull` or `jobs` to discover a detail link. Starting at `review` or `job` is refused. For a real-time dwell on a
particular page, set `FC_TRAFFIC_SECONDS=600` and `FC_TRAFFIC_PAGE=queue`
(or another page name), without replay. Keep raw results outside Git.

### First visit on a slow phone

Build the current and previous daemons with their respective web assets. Point
`FC_TRAFFIC_PRIOR` at the previous binary. For example, from the new checkout run

```sh
FC_TRAFFIC_FCD="$PWD/bin/fcd" FC_TRAFFIC_PRIOR="/absolute/path/to/previous/bin/fcd" heavy go test -tags=packaged_smoke -run '^TestWebsiteTraffic$' -count=1 -timeout=16m -v ./tools/packagedsmoke
```

This mode uses only the disposable fixture. Each page gets a new browser
context with a login cookie. For the second pass a separate tab loads the
same page with the previous build first. Both builds use the same loopback
address and the current fixture API. Chromium decides which files it can
reuse. A 390px viewport, fourfold CPU slowdown, 150ms network latency,
1.6 Mbps down and 750 kbps up approximate a slow phone. This excludes real
DNS and TLS setup. The read-only fixture skips the rounds editor when the queue has no edit controls.

`timing.usefulMS` measures from navigation to the frame after the page first
renders its own data, such as a populated job list or an empty Inbox message.
The selectors are in `first-visit.mjs`. The rounds editor measures from the
click. `timing.timeline` lists completed network reads by category or API
route, encoded bytes, start, first byte and finish in milliseconds from
navigation or the rounds click. Overlapping reads can share a round trip. Streams are counted
separately.
