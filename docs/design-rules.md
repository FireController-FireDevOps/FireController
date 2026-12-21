# Design Rules

**In short:** standing rules per area that changes must not break. Check the rules for your area before a change and add a rule when Ben sets one. Where a test enforces a rule, it is named. Decided product behaviours with their own pinning tests stay in the [behaviour register](behaviour-register.md).

## GUI

- **Labels never wrap.** Status labels on pills, badges and tiles fit on one line at the narrowest width they render at. Shorten the label rather than let it wrap, and keep the full wording in the hover text. Enforced for review pill labels by `webapp/scripts/pill-label-fit.mjs`, run by `make browser-smoke`, which renders each label at the 76px minimum pill width with the shipped Inter face. Add a new pill label to its list.
- **Times are relative.** Show ages and waits ("3h ago", "retry in 16m"), never clock times. The exact time goes in the hover text. See [B05](behaviour-register.md#b05-gui-times-are-relative).
- **Parts are separated by a gap, never a "·".** Render a run of parts with `DetailParts` or `DetailGap` from `webapp/src/detail-separator.tsx`, which show a double-space gap. Gap: a few older detail lines still show a literal "·".
- **Only use wording that exists or Ben picked.** Reuse a label the GUI already uses for the same thing. Offer a new label or phrasing to Ben with options rather than inventing it.
- **Check your own screenshots.** Render with Inter, not the machine's fallback font: a fallback font measures wider and gives false wraps.
