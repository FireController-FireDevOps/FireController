# GUI Design Rules

**In short:** standing GUI rules that changes must not break. Add a rule here when the user (the person who runs this project) sets one. Where a test enforces a rule, it is named. Other areas get their own file in this folder when they have rules.

- **Labels never wrap.** Status labels on pills, badges and tiles fit on one line at the narrowest width they render at. Shorten the label rather than let it wrap, and keep the full wording in the hover text. Enforced for review pill labels by `webapp/scripts/pill-label-fit.mjs`, run by `make browser-smoke`, which renders each label at the 76px minimum pill width with the shipped Inter face. Add a new pill label to its list.
- **Times are relative.** Show ages and waits ("3h ago", "retry in 16m"), never clock times. The exact time goes in the hover text. See [B05](../behaviour-register.md#b05-gui-times-are-relative).
- **Parts are separated by a gap, never a "·".** Render a run of parts with `DetailParts` or `DetailGap` from `webapp/src/detail-separator.tsx`, which show a double-space gap. Gap: a few older detail lines still show a literal "·".
- **Only use wording that exists or the user picked.** Reuse a label the GUI already uses for the same thing. Offer a new label or phrasing to the user with options rather than inventing it.
- **Modals are rare, and an edit modal closes when its save succeeds.** Prefer inline controls. When a popup edits something, a successful save closes it, which confirms the change and saves a click. A failure keeps it open with the error and the retry. Use `useCloseOnSuccess` in `webapp/src/review-scheduling.tsx`, as the round, close, pause and scheduling dialogs do.
- **Check your own screenshots.** Render with Inter, not the machine's fallback font: a fallback font measures wider, gives false wraps and shows most weights as bold. With a private fontconfig, put Inter first and keep the other fonts, or icons turn into boxes.
- **Mock up options from the real page.** Use the app's own markup and CSS, change only what was asked about, and label anything new as an option. Put the options on one page with numbered questions, shown at phone width too.
