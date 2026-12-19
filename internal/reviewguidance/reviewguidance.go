// Package reviewguidance holds worker-facing review guidance shared by the
// finding decide/fix tools and the review-results notice.
package reviewguidance

// FixTheClass stops one-case-at-a-time fixes from feeding the next round.
const FixTheClass = "When findings look related, or one stems from an earlier fix, consider fixing the shared cause with the smallest change that covers the whole class, plus a test for the class."

// RouteOrDefer separates work still to do (a route) from a decision not to do
// it (a deferral). Unassigned routes are normal, so no one stops to pick a PR.
const RouteOrDefer = "If a valid finding still needs fixing and you won't fix it here, route it. Leave it unassigned unless the PR that should fix it is obvious; unassigned is normal, so don't stop to pick a target. Defer only when you've decided it isn't worth fixing at all, and say why. Never defer high or critical. A gap with no finding behind it is a route entry (review_route_create)."

// Guidance is shown wherever a worker decides or fixes review findings.
const Guidance = FixTheClass + " " + RouteOrDefer
