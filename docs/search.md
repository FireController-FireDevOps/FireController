# Project Search

Search the selected project's retained jobs, notes and review findings. The search index is a disposable, private derived view, rebuilt from retained source records. Each project gets a separate word table when its first searchable record is indexed. Archiving retains its table; deletion removes it on the next index refresh. It does not query providers, use a model, search inbox messages or change domain records. Current project read authority is checked even when there are zero matching records, and returned text is read again from the authoritative project records.

## Search words and bounds

Supply 1–12 terms (each unquoted word or closed quoted phrase), up to 200 UTF-8 bytes. Every unquoted word must match independently within one indexed document, so `alpha-beta` matches like `alpha beta`, in either order. A job has one document for its current title, brief and IDs and a separate document for each retained progress entry, which repeats the current title. Terms split between the brief and a progress entry, or between different progress entries, do not combine into a match. Words longer than one Unicode code point after folding also match longer words starting with that word; one-code-point words, including digits, match only themselves. A quoted phrase matches consecutive exact words in order. Words consist of modern Unicode letters, numbers and private-use characters, with the same case and accent folding in the index, query and displayed highlights. Punctuation and emoji separate words and are not interpreted as database query syntax; a query with no words is invalid.

The overview returns the best five of each kind by default. Choose a kind to page that kind (default 20, maximum 100); retain the exact query and kind with each cursor. Cursor offsets are bounded and count ranked indexed owners examined, not returned items. Cursors bind the selected project’s indexed ranking snapshot. If its index changes or reopens before continuation, the service returns `search_cursor_changed` (409): restart at the first page without a cursor. Changes in other projects do not invalidate this cursor. Each page rechecks current records and can examine up to 100 additional ranked owners per kind to replace stale matches. If that bound is reached, a short or empty page can still have an advancing cursor; continue with it rather than assuming the search is exhausted. Continuation offsets cannot exceed 1,000 examined owners. At this ceiling a response can have no cursor even while indexed counts show more matches; narrow the query to reach additional relevant records. Ranking uses only the selected project’s records; other projects do not contribute. Counts describe the indexed matches, not a claim that every source has already been indexed. `indexing: true` means the current index generation has not finished its startup comparison, including when a previously built index was reopened. Even when it is false or omitted, new or edited records can be missing until the background reader follows their change events. Usually this takes a few seconds, but can take longer after a failed refresh. Retry a recent search; counts do not guarantee current completeness.

Matches include a bounded snippet, the field or earlier progress location, and a retained identifier. A finding is identified by the run ID and stable `source_finding_id`; `finding` records its observed position, which can change after import; the browser links to the corresponding finding in the retained run. Open the actual job, note or run for full evidence.

## Interfaces

Use the worker's bound launcher in place of `fc`:

```sh
fc search all backup
fc search jobs 'release validation' --limit 20
fc search notes '"deployment gate"'
fc search findings backup --limit 20
fc search notes --limit 20 -- --force
```

For words that look like options, put all options before the end-of-options marker `--`. Everything after the marker is query text, including `--profile` or `--limit`; shell grouping quotes alone do not escape option names. Use the returned cursor with the same query and kind. Help is local: `fc search help` and `fc search findings --help`. The MCP tool `project_search` accepts query, optional kind (job, note, finding), limit and cursor.

The authenticated read-only route is `GET /api/v1/projects/{project_id}/search` with query parameters q, kind, limit and cursor. Its response binds the project and query and returns counts, items, continuation state and optional indexing state. An unready index returns a temporary service response rather than fabricating an empty answer.

The private browser Search page uses the same route, scopes its data to the current connection and links findings by their stable source identity. Search is not a public website projection, and an installed/native browser proof remains separate from source and unit checks.
