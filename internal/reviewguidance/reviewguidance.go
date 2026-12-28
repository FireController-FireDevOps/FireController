// Package reviewguidance holds worker-facing review guidance shared by the
// finding decide/fix tools and the review-results notice.
package reviewguidance

// FixTheClass stops one-case-at-a-time fixes from feeding the next round.
const FixTheClass = "Before fixing, compare the last three completed reviews of this PR (review_runs and review_run). If a file or kind of fault recurs, check prior fixes, fix the shared cause and test the whole class. Decide each finding independently. Use draft for a substantial rebuild or scope change. Ordinary fixes stay ready."

// RouteOrDefer separates work to do (a route) from work that can wait (a
// deferral) and from what we won't do (a rejection). Unassigned routes are
// normal, so no one stops to pick a PR.
const RouteOrDefer = "If a valid finding still needs fixing and you won't fix it here, route it. Leave it unassigned unless the PR that should fix it is obvious; unassigned is normal, so don't stop to pick a target. Defer one that is real but can wait. Reject one we won't fix because it's wrong, already handled, far-fetched or not worth it, and say which. Never defer a major finding or reject one as not worth it. A gap with no finding behind it is a route entry (review_route_create)."

// Guidance is shown wherever a worker decides or fixes review findings.
const Guidance = FixTheClass + " " + RouteOrDefer
