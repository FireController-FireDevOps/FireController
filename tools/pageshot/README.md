# Page pictures

**In short:** one command opens a FireController page as a real browser would and saves a picture of it, using a sign-in that can only look. Use it to check a live private page.

```sh
npm --prefix webapp ci   # once per checkout
(cd webapp && npx --no-install playwright install chromium)
node tools/pageshot/pageshot.mjs reviews --size phone
node tools/pageshot/pageshot.mjs jobs/JOB_ID --full
node tools/pageshot/pageshot.mjs 'settings?section=reviews' --scroll-to 'Git fetch budget'
node tools/pageshot/pageshot.mjs delivery --project other-project
```

It prints one line of JSON: the picture, a text file with the page's visible words, whether the page finished loading (`state`), whether more page continues below the picture (`cut_off`) and any requests the page made that failed. Open the picture to check the layout; read the text file to check wording. The picture and text are separate, bounded browser observations of the same settled main-frame route. Matching text and layout before and after the picture detects ordinary changes, not every transient update; this is not an atomic renderer or application snapshot. `--help` lists the options.

Agents connected to a controller that has page pictures turned on can instead call the [`page_picture` tool](../../docs/page-pictures.md). `capture.mjs` takes the picture for both; `service.mjs` is the browser service behind the tool.

## Local copies

`--base-url http://127.0.0.1:PORT` takes the picture from a site served on this computer instead, such as a static demo. It reads no profile, sends no key and does not sign in, and it refuses any address that is not this computer. Give the full page path, or name the project with `--project`.

## What it can and cannot see

- The server enforces view-only. The key has `read` permission alone, so the server refuses every change made with it or with a browser session opened from it. The command also refuses to run with a key that can change anything.
- A view-only visitor is not shown the controls for making changes, such as review scheduling and round buttons, or the manager-only parts of Settings. Settings itself is shown without anything to save. Check the rest on a local build.
- Pictures use the Inter font. People whose device lacks Inter see their own system font, so exact text widths can differ.

## Keeping it private

Pictures go to `~/.local/state/firecontroller/page-shots`, readable only by you, and the newest 100 are kept. Files whose modification times are within ten minutes of the current PC clock are also kept, even when that temporarily exceeds 100 pictures. A larger clock correction can remove another newly saved scratch capture before its command reports it; take the picture again if its files are missing. This grace period is not a cross-process reservation. The command refuses an output folder inside a Git checkout. Never add a picture of a private page to a commit, a PR or a public page.

The key stays in its own file. It is sent only to the profile's server, is never given to the page and is never printed.

## Setting up the key

A project manager does this once per computer. Put a new random secret in an owner-only file, register it with `fc credentials grant --credential-file FILE --permission read --key KEY`, and give it other projects with `fc credentials add CREDENTIAL_ID --permission read --project PROJECT_ID --key KEY`. Never use a person's own login.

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
