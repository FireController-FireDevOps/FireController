// Package reviewguidance holds worker-facing review guidance shared by the
// finding decide/fix tools and the review-results notice.
package reviewguidance

// FixTheClass is shown wherever a worker decides or fixes review findings,
// so one-case-at-a-time fixes stop feeding the next round.
const FixTheClass = "When findings look related, or one stems from an earlier fix, consider fixing the shared cause with the smallest change that covers the whole class, plus a test for the class. Record a known gap you will not fix now in FireController: route the finding to the PR that should fix it, or add a route entry (review_route_create) for a gap with no finding behind it."
