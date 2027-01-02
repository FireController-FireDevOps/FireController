# GUI Design Rules

**In short:** standing GUI rules that changes must not break. Add a rule here when the user (the person who runs this project) sets one. Where a test enforces a rule, it is named. Other areas get their own file in this folder when they have rules.

- **Use the shared pieces.** The same thing looks the same on every page. States and counts use `Chip`, folded bars `fold`, actions inside text `text-button`, rows of small buttons `small-buttons`, "nothing here" lines `empty-line`, and text the `--text-*` sizes, all in `webapp/src/shared.css`. A page's own stylesheet places them and doesn't restyle them. A colour role has one fallback colour, which `presentation.test.tsx` checks.
- **Long lists grow.** A list that doesn't fit ends with `LoadMore` from `webapp/src/paged-read.tsx`, which adds the next page under what is shown. A list that fits has no button. There is no Previous or Next.
- **Saving looks the same everywhere.** Put a form's buttons in `FormButtons` from `webapp/src/form-actions.tsx`: under the fields, the red save button first. A saved change shows the green "Saved" of `ActionNotice` beside the button.
- **A greyed-out button says why**, beside it, in a few words ("Enter a name first."). `FormButtons` takes the reason.
- **Risky buttons take a second tap.** Archive, retire, take down and disconnect use `ConfirmButton`: the first tap turns the button into "Confirm ..." with Cancel next to it. The browser's own confirm box only guards unsent work when leaving a page.
- **An empty list names what is empty**, and the filter it is under ("No closed jobs for Newcomer.").
- **Labels never wrap.** Status labels on pills, badges and tiles fit on one line at the narrowest width they render at. Shorten the label rather than let it wrap, and keep the full wording in the hover text. Enforced for review pill labels by `webapp/scripts/pill-label-fit.mjs`, run by `make browser-smoke`, which renders each label at the 76px minimum pill width with the shipped Inter face. Add a new pill label to its list.
- **Times are relative.** Show ages and waits ("3h ago", "retry in 16m"), never clock times. The exact time goes in the hover text. See [B05](../behaviour-website.md#b05-gui-times-are-relative).
- **Parts are separated by a gap, never a "·".** Render a run of parts with `DetailParts` or `DetailGap` from `webapp/src/detail-separator.tsx`, which show a double-space gap. Gap: a few older detail lines still show a literal "·".
- **Only use wording that exists or the user picked.** Reuse a label the GUI already uses for the same thing. Offer a new label or phrasing to the user with options rather than inventing it.
- **Modals are rare, and an edit modal closes when its save succeeds.** Prefer inline controls. There is one kind of popup, `Popup` in `webapp/src/popup.tsx`: centered over the dimmed page. Reuse it. When a popup edits something, a successful save closes it, which confirms the change and saves a click. A failure keeps it open with the error and the retry. Use `useCloseOnSuccess` in `webapp/src/review-scheduling.tsx`, as the round, close, pause and scheduling dialogs do.
- **Check your own screenshots.** Render with Inter, not the machine's fallback font: a fallback font measures wider, gives false wraps and shows most weights as bold. With a private fontconfig, put Inter first and keep the other fonts, or icons turn into boxes. The [page picture command](https://github.com/FireController-FireDevOps/FireController/blob/7b77b4eddd6d239ae2fc184ee060f9561edaae1e/tools/pageshot/README.md) takes them in Inter. For a change that isn't live, point it at a local copy or the demo: `node tools/pageshot/pageshot.mjs reviews --size phone --project HANDLE --base-url http://127.0.0.1:PORT`. After a deploy, leave out `--project` and `--base-url` to see the live site, view-only.
- **Mock up options from the real page.** Use the app's own markup and CSS, change only what was asked about, and label anything new as an option. Put the options on one page with numbered questions, shown at phone width too.

## Decisions by task

See the [full register](../behaviour-register.md) for the reasons and tests.

### Pages and navigation

- [B85 The website's pages stay plain](../behaviour-website.md#b85-the-websites-pages-stay-plain)
- [B57 Delivery and Review queue have separate tabs](../behaviour-website.md#b57-delivery-and-review-queue-have-separate-tabs)
- [B86 A phone's tabs are a bar at the bottom](../behaviour-website.md#b86-a-phones-tabs-are-a-bar-at-the-bottom)
- [B118 Desktop project tabs stay below the header](../behaviour-website.md#b118-desktop-project-tabs-stay-below-the-header)
- [B107 The Project page introduces the project](../behaviour-website.md#b107-the-project-page-introduces-the-project)
- [B106 Visitors can look round, and never see anything private](../behaviour-website.md#b106-visitors-can-look-round-and-never-see-anything-private)
- [B61 Sign in opens over the page](../behaviour-website.md#b61-sign-in-opens-over-the-page)
- [B105 Only Sign out signs other tabs out](../behaviour-website.md#b105-only-sign-out-signs-other-tabs-out)

### Popups and controls

- [B62 Edit popups open as a centered dialog](../behaviour-website.md#b62-edit-popups-open-as-a-centered-dialog)
- [B63 Pictures and agents' pages open in the same popup](../behaviour-website.md#b63-pictures-and-agents-pages-open-in-the-same-popup)
- [B101 Small numbers have − and + buttons](../behaviour-website.md#b101-small-numbers-have--and--buttons)
- [B84 Agents can look at any page](../behaviour-website.md#b84-agents-can-look-at-any-page)

### Queue rows and PR links

- [B44 Every row of the desktop review queue starts with a status](../behaviour-website.md#b44-every-row-of-the-desktop-review-queue-starts-with-a-status)
- [B59 Queue rows keep their height on phones](../behaviour-website.md#b59-queue-rows-keep-their-height-on-phones)
- [B60 A queue row and its side panel are one colour](../behaviour-website.md#b60-a-queue-row-and-its-side-panel-are-one-colour)
- [B52 Back from PR review history resumes the queue's reading position](../behaviour-website.md#b52-back-from-pr-review-history-resumes-the-queues-reading-position)
- [B25 Optional review facts sit below the desktop slots](../behaviour-website.md#b25-optional-review-facts-sit-below-the-desktop-slots)
- [B56 The CI pill uses one required-check window](../behaviour-website.md#b56-the-ci-pill-uses-one-required-check-window)
- [B89 PR titles open our page, and only the GitHub link opens GitHub](../behaviour-website.md#b89-pr-titles-open-our-page-and-only-the-github-link-opens-github)
- [B92 A PR that isn't based on the one before it shows its base in red](../behaviour-website.md#b92-a-pr-that-isnt-based-on-the-one-before-it-shows-its-base-in-red)
- [B108 Every PR waiting for a review shows its place, then what it waits for](../behaviour-reviews.md#b108-every-pr-waiting-for-a-review-shows-its-place-then-what-it-waits-for)
- [B109 A place in the queue counts as the next review](../behaviour-reviews.md#b109-a-place-in-the-queue-counts-as-the-next-review)

### Findings and review history

- [B88 A review's own page is one short card, then its findings](../behaviour-website.md#b88-a-reviews-own-page-is-one-short-card-then-its-findings)
- [B70 Findings are listed by severity, then decision](../behaviour-reviews.md#b70-findings-are-listed-by-severity-then-decision)
- [B68 Review rounds are scored major 5, minor 2, trivial 1](../behaviour-reviews.md#b68-review-rounds-are-scored-major-5-minor-2-trivial-1)
- [B69 "Levelled off" is advice only](../behaviour-reviews.md#b69-levelled-off-is-advice-only)

### People and messages

- [B73 Every part of an inbox card is its own zone](../behaviour-website.md#b73-every-part-of-an-inbox-card-is-its-own-zone)
- [B74 A person's inbox starts with their questions](../behaviour-jobs.md#b74-a-persons-inbox-starts-with-their-questions)
- [B75 An answer is confirmed where the question was](../behaviour-jobs.md#b75-an-answer-is-confirmed-where-the-question-was)
- [B76 Every worker has a page, and switching is quick](../behaviour-website.md#b76-every-worker-has-a-page-and-switching-is-quick)
- [B72 A message from a job page goes to the agent that has the job](../behaviour-jobs.md#b72-a-message-from-a-job-page-goes-to-the-agent-that-has-the-job)

### Health and usage

- [B03 The health banner shows real faults only](../behaviour-website.md#b03-the-health-banner-shows-real-faults-only)
- [B20 Health has its own tab](../behaviour-website.md#b20-health-has-its-own-tab)
- [B111 Show when a Codex worker is out of usage](../behaviour-website.md#b111-show-when-a-codex-worker-is-out-of-usage)
- [B112 Show Claude usage without spending it](../behaviour-website.md#b112-show-claude-usage-without-spending-it)
