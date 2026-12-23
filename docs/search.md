# Project Search

Search the selected project's retained jobs, notes and review findings. The search index is a disposable, private derived view, rebuilt from retained source records. It does not query providers, use a model, search inbox messages or change domain records. Current project read authority is checked even when there are zero matching records, and returned text is read again from the authoritative project records.

## Search words and bounds

Supply 1–12 terms, up to 200 UTF-8 bytes. Every term must match; words with more than one character can match longer words starting with that word. A quoted phrase matches its words in order. Words consist of modern Unicode letters, numbers and private-use characters, with the same case and accent folding in the index, query and displayed highlights. Punctuation and emoji separate words and are not interpreted as database query syntax; a query with no words is invalid.

The overview returns the best five of each kind by default. Choose a kind to page that kind (default 20, maximum 100); retain the exact query and kind with each cursor. Cursor offsets are bounded. Counts describe the indexed matches, not a claim that every old source has already been indexed. During initial indexing the response can report that matches are incomplete.

Matches include a bounded snippet, the field or earlier progress location, and a retained identifier. A finding is identified by the run ID and its position in that run; the browser links to the corresponding finding in the retained run. Open the actual job, note or run for full evidence.

## Interfaces

Use the worker's bound launcher in place of `fc`:

```sh
fc search all backup
fc search jobs 'release validation' --limit 20
fc search notes '"deployment gate"'
fc search findings backup --limit 20
```

Use the returned cursor with the same query and kind. Help is local: `fc search help` and `fc search findings --help`. The MCP tool `project_search` accepts query, optional kind (job, note, finding), limit and cursor.

The authenticated read-only route is `GET /api/v1/projects/{project_id}/search` with query parameters q, kind, limit and cursor. Its response binds the project and query and returns counts, items, continuation state and optional indexing state. An unready index returns a temporary service response rather than fabricating an empty answer.

The private browser Search page uses the same route, scopes its data to the current connection and links findings to their original positions. Search is not a public website projection, and an installed/native browser proof remains separate from source and unit checks.
