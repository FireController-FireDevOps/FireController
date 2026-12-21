# Retained review lane audit

Read a configured lane with `fc reviews lane-diagnostic --channel cli` (or `hosted`). The service uses only retained source and current local policy in one read transaction. It does not refresh GitHub, start or resume reviews, contact a provider, or change routing or eligibility.

Rows stay in configured queue order. `locally_ready` is only the result of the base's existing local evaluator and predecessor checks. Missing or changed source stays unknown. A real predecessor hold includes its number and local reason. The snapshot timestamps are not proof of current provider state. A Hosted pre-child selection journal entry is not proof of a provider run.

Use `fc reviews decision-history --channel hosted --limit 20` for completed local selection decisions. If a response has more results, pass its last sequence as `--before` with the same channel. Retention and coalesced occurrence counts are reported explicitly. The project/channel-scoped `omitted_recent_passes` count is a process-local lower bound: it resets on restart and can fall when older entries are evicted from the in-memory ring. Zero does not prove that no passes were omitted, and absent history is not proof that no selection occurred. Compare with [retained review activity](review-activity.md) to distinguish previous local selections from completed reviews.

The MCP equivalents are `review_lane_diagnostic` and `review_selection_decision_history`; both require an explicit channel.

The two authenticated project read endpoints are `GET /api/v1/projects/{project_id}/reviews/lanes/{channel}/diagnostics` and `GET /api/v1/projects/{project_id}/reviews/lanes/{channel}/decisions`. The latter takes optional `before` and `limit` integers. Neither endpoint admits reviews or changes the rules used by the scheduler.
