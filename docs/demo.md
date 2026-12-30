# Demo Website

**In short:** `make demo` opens the real website on made-up data that never moves. It has an example of every state the website can show, so you can look through them, compare a page before and after a change, or show someone FireController without an account.

## Open it

```sh
npm --prefix webapp ci --ignore-scripts --no-audit --no-fund   # once
make demo
```

Then open <http://127.0.0.1:4173>. The bar identifies [FireController](https://firedevops.net/firecontroller), names the current sample project and links to all pages and states. It needs no service, sign-in or database. `npm --prefix webapp run demo:edit` does the same and reloads as you edit.

- **Lantern** is a sample reading app. Its header explains what readers can do with it.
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

## Compare the whole site

`make site-pack` takes a picture of every demo page and each worker's About section, on phone and computer, signed in and signed out, and puts them on one web page. It prints the address of that page when it is done. Use it to look over the whole site at once, or to see everything a change touched.

```sh
make site-pack                                              # one version: an overview
make site-pack VERSIONS="Live=origin/develop New=HEAD"      # before and after
make site-pack VERSIONS="Now=HEAD A=look-a B=look-b"        # two new looks beside today's
make site-pack VERSIONS="Live=origin/develop New=HEAD" ONLY=inbox
```

Give one to three versions, each `NAME=` and a commit, a branch or the folder of a built demo. Changes you have not committed are not in a branch, so run `make demo-build` and give `New=dist/demo` for those. `ONLY` keeps the pages with that word in their part of the site, title or address, and `TITLE` names the page.

With more than one version, each picture is compared with the first version's, and parts that only moved up or down count as the same:

- **Changes that many pages share** comes first. A new menu, for example, is on every page, so it is shown once with the number of pages it is on.
- **Pages with a change of their own** are side by side, and each picture starts at that change. Open one to see the whole page, with bars beside everything that differs.
- **Not in every version** has pages that only some versions have.
- **Pages with only the shared changes** and **The same** are closed lists at the end.

Every version runs on its own made-up data, so a page can also differ because its example did. The pictures only ever show the demo, never a real project.

It uses one browser and one page at a time. Packs and built versions stay outside the repository, in `~/.local/state/firecontroller/site-packs`, and each run deletes all but the newest five packs and four builds. It is a tool for looking, not a check: no gate or release runs it.

## A public copy

`make demo-build` writes the demo to `dist/demo` as plain files, so any static host can serve it as a view-only site. It has no connection to a FireController instance: there is no key or address in it, and its `_headers` file asks the browser to refuse every connection and search engines not to list it.

The host needs to do two things:

- Serve `index.html` for an address that is not a file, as single-page sites need.
- Send the headers in `_headers`. Cloudflare and Netlify read that file themselves; on another host, copy them into its settings.
