# Page pictures

**In short:** one command opens a FireController page as a real browser would and saves a picture of it, using a sign-in that can only look. Use it to check a live private page.

```sh
npm --prefix webapp ci   # once per checkout
(cd webapp && npx --no-install playwright install chromium)
node tools/pageshot/pageshot.mjs reviews --size phone
node tools/pageshot/pageshot.mjs jobs/JOB_ID --full
node tools/pageshot/pageshot.mjs delivery --project other-project
```

It prints one line of JSON: the picture, a text file with the page's visible words, whether the page finished loading (`state`), whether more page continues below the picture (`cut_off`) and any requests the page made that failed. Open the picture to check the layout; read the text file to check wording. `--help` lists the options. The picture and text are separate, bounded observations of the same settled main-frame route. Matching text and layout before and after the picture can detect ordinary changes but not every transient update; this is not an atomic renderer or application snapshot.

Agents connected to a controller that has page pictures turned on can instead call the [`page_picture` tool](../../docs/page-pictures.md). `capture.mjs` takes the picture for both; `service.mjs` is the browser service behind the tool.

## Local copies

`--base-url http://127.0.0.1:PORT` takes the picture from a site served on this computer instead, such as a static demo. It reads no profile, sends no key and does not sign in, and it refuses any address that is not this computer. Give the full page path, or name the project with `--project`.

## What it can and cannot see

- The server enforces view-only. Use a key with `read` permission alone. The server always creates an explicitly read-only browser session, even when a supplied key has wider access. The command refuses any session offering write or presentation capabilities.
- A view-only visitor is not shown the controls for making changes, such as writable Settings controls, review scheduling and round buttons. Check those on a local build.
- Pictures use the Inter font. People whose device lacks Inter see their own system font, so exact text widths can differ.

## Keeping it private

Pictures go to `~/.local/state/firecontroller/page-shots`, readable only by you, and pruning targets the newest 100. Concurrent captures receive a ten-minute file-age grace; a subsequent pruning pass removes expired overflow. A PC clock correction of more than ten minutes backwards can remove another command’s fresh scratch picture before it reports the paths. If that happens, take another picture. The command refuses an output folder inside a Git checkout. Never add a picture of a private page to a commit, a PR or a public page.

The key stays in its own file. It is sent only to the profile's server, is never given to the page and is never printed.

## Setting up the key

A project manager does this once per computer. Put a new random secret in an owner-only file and register it with `fc credentials grant --credential-file FILE --permission read --key KEY`. Never use a person's own login. To give the existing credential read access to another project, use `POST /api/v1/projects/{project_id}/credentials/{credential_id}` with `{"permissions":["read"]}` as described in [adding an existing login or connector](../../docs/project-lifecycle.md#adding-an-existing-login-or-connector). The project manager must manage both the target project and another project where the credential is active; otherwise arrange separate provisioning. The CLI does not add existing credentials to other projects.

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
