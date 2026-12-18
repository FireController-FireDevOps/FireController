// Package reviewguidance holds worker-facing review guidance shared by the
// MCP tools, CLI watch output and controller notices.
package reviewguidance

// FixTheClass is shown wherever a worker decides or fixes review findings,
// so one-case-at-a-time fixes stop feeding the next round.
const FixTheClass = "Fix the class, not the instance: check whether a finding repeats an earlier or sibling finding, or was caused by an earlier fix. If so, fix the shared cause once and add one test that covers the whole class. List deferred gaps in the PR description so later rounds stop re-raising them."
