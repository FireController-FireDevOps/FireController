# Project search

**In short:** one search finds words in a project's jobs, notes and review findings, finished ones included. It is plain word matching inside the service: no AI, no provider calls. The website has a Search page, agents have the `project_search` tool, and the CLI has `search`.

## What it searches

- **Jobs:** the title, the brief and every progress entry still kept (summary, next action, blocker, evidence). Matches in one job come back as one result. A match in an older entry has `field: "earlier_progress"` and that entry's time.
- **Notes:** the current text. The first line is shown as the title.
- **Findings:** the title, detail, decision reason and fix proof, plus the run ID, PR number, channel, severity, decision and commit SHAs. Only the latest version of each run counts.

Inbox messages are not searched, because they belong to their sender and recipient. Neither are checklists or superseded briefs.

## Words

- Every unquoted word must match independently within one indexed document, so `alpha-beta` matches like `alpha beta`, in either order. A job has one document for its current title, brief and IDs and a separate document for each retained progress entry, which repeats the current title. Terms split between the brief and a progress entry, or between different progress entries, do not combine into a match. Words longer than one Unicode code point after folding also match longer words starting with them, so `back` finds `backups`. A one-code-point word, including a digit, matches only itself.
- `"backup lock"` in quotes matches consecutive exact words in order.
- Words are letters, numbers and private-use characters. Capital letters and accents don't matter, and punctuation and emoji only separate words, so a word next to an emoji is still found. A search with no words is refused. IDs and commit SHAs can be shortened.
- A search holds 1 to 12 terms (each unquoted word or closed quoted phrase), up to 200 UTF-8 bytes. Results are ordered by how well they match within the selected project; other projects do not contribute to ranking. A match in a title counts most, after IDs.

## Reading results

`GET /api/v1/projects/{project_id}/search` takes `q` and optionally `kind` (`job`, `note` or `finding`), `limit` (1–100) and `cursor`. It needs ordinary project read access.

- Without `kind` it returns the best 5 of each kind, or `limit` of each, and no cursor. `counts` holds the total for each kind.
- With `kind` it returns 20 at a time and a `cursor` while `has_more` is true, up to about the first 1,000 matches. Cursors bind the selected project’s indexed ranking snapshot. If its index changes or reopens before continuation, the service returns `search_cursor_changed` (409): restart at the first page without a cursor. Changes in other projects do not invalidate this cursor.
- Each result has the record's `id`, `title`, a short plain `snippet`, the `field` it came from, `status` and `at`. A finding's `id` is its run and `finding` is its place in that run, counted from 0. An import can change that place, so match a finding by its `source_finding_id`, which stays the same.
- `indexing: true` means the current index generation has not finished its startup comparison, including when a previously built index was reopened. Even when it is false or omitted, new or edited records can be missing until the background reader follows their change events. Usually this takes a few seconds, but can take longer after a failed refresh. Retry a recent search; counts do not guarantee current completeness.
- `search_unavailable` (503) means the index has not opened yet. Try again in a minute.

```sh
fc search all 'backup lock'
fc search findings '"never released"' --limit 50
fc search notes --limit 20 -- --force
```

For words that look like options, put all options before the end-of-options marker `--`. Everything after the marker is query text, including `--profile` or `--limit`; shell grouping quotes alone do not escape option names.

Read the full record with the job, note or review run tools.

## How it stays fast and private

The service keeps a word index in its own file, `<data-dir>/search-index/words.sqlite`. It holds which words are in which record and never the text. Each project gets a separate word table when its first searchable record is indexed. Archiving retains that table; deleting a project removes it on the next index refresh. It is not backed up and can be deleted while the service is stopped: a missing, damaged or outdated index is rebuilt from the database, which took about 4 minutes on the live server for a 1.4 GB database. Searches work meanwhile, with `indexing` set.

One background reader keeps it current. It follows the event log every few seconds, so a change is normally searchable within about 5 seconds, and compares everything at start and every 6 hours. It never uses the database writer.

A search first reads the index, for that project only, and then reads each matching record from the database under the caller's current access. A record that has gone, or has changed and no longer matches, is left out, so a page can hold fewer results than its count suggests. To fill the page, a search looks at up to 100 more ranked matches of that kind. If those run out, a short or even empty page can still have a `cursor`: carry on with it rather than taking the search as finished. When a job is renamed, its progress entries are indexed again under the new title. At most two searches run at once, each for up to 2 seconds.

`TestSearchStaysSmallAtRealSize` checks this against a database the size of the live one.
