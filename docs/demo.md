# Demo Website

**In short:** `make demo` opens the real website on made-up data that never moves. It has an example of every state the website can show, so you can look through them, compare a page before and after a change, or show someone FireController without an account.

## Open it

```sh
npm --prefix webapp ci --ignore-scripts --no-audit --no-fund   # once
make demo
```

Then open <http://127.0.0.1:4173/demo.html>, which links to every page. It needs no service, sign-in or database. `npm --prefix webapp run demo:edit` does the same and reloads as you edit.

- **Lantern** is a made-up project that looks like a busy one.
- **State gallery** has one item for each state, named after what it shows.
- Smaller projects cover what only one PR can show at a time (the front of the queue), a project with nothing in it, and reads that fail.

The clock is stopped, so ages and countdowns read the same every time. Nothing can be saved: a button that would change something says so instead. Links to the made-up GitHub repositories also stay on the page.

## How it works

The build is the ordinary website with one extra script (`webapp/demo/main.ts`) loaded first. That script stops the clock and answers every request to `/api/` from the data in `webapp/demo/data/`. The website's own code is unchanged, and none of the demo is included in the normal build.

| File | What it holds |
| --- | --- |
| `data/lantern.ts`, `data/gallery.ts`, `data/world.ts` | The made-up projects |
| `data/settings.json` | The real list of settings, written by `make browser-types` |
| `respond.ts` | Turns that data into the service's answers |
| `pages.ts` | The links on the index page |

## Adding a state

`webapp/demo/demo.test.tsx` runs in `make browser-check`. It fails and names the value when a status in the generated API types, a review label, a health alert or a blocker kind has no example. Add one to the State gallery, titled after what it shows. Use made-up names only: the owner in every repository name is `lantern--demo`, which GitHub does not allow as an account name.

With `make demo` running, `make demo-walk` opens every page at desktop and phone size and reports script errors, requests that leave the page and sideways scrolling.

## A public copy

The output in `dist/demo` is plain files, so any static host can serve it. It has no connection to a real FireController instance: there is no key or address in it, and its `_headers` file tells the browser to refuse every connection.

```sh
VITE_DEMO_PUBLIC=1 make demo-build
```

`VITE_DEMO_PUBLIC` adds a strip saying that the data is made up. On Cloudflare Pages, upload `dist/demo` to a project of its own. Pages reads `_headers` from there, and serves the website for every address that is not a file because there is no `404.html`. Don't add a catch-all `_redirects` file: Pages would apply it to the scripts and styles too. No public copy is hosted today. Search engines are asked not to list it.
