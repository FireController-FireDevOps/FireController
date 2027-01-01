# Website decisions

[Behaviour register](behaviour-register.md)

## B03 The health banner shows real faults only

- **Rule:** the health list, banner and phone pushes show real faults. Agent work waits (owned conditions) stay off them. The opt-in, non-critical "stuck work" line includes eligible front-of-queue PR waits, stalled reviews and overdue job or launch conditions. Platform faults show on every project page to those who may see them; stuck work shows only on its own project's pages, to its readers. On phones the Notices button carries the number of notices in its panel, fills only while one is new to that device, and is absent when there are none. A bad restart leaves the banner after an hour without another; the Health page keeps it.
- **Why:** a banner full of normal waits hides the faults that need the user.
- **Origin:** a375cfd0 (11 Dec 2026); project scoping, the user 20 Dec 2026 ("same user" sees platform alerts everywhere; stuck jobs are not platform alerts); the number and fill, the user 24 Dec 2026 (a filled button with nothing to act on behind it).
- **Pinned by:** `internal/instancehealth/instancehealth_test.go`: `TestFaultStopAlertsOnlyForRealFaults`, `TestBlockedReviewRemindsOnlyTheOwner`; `webapp/src/health-banner.test.tsx`: "shows front-of-queue stuck work as its own non-critical line, without health issues", "puts both notices in the header as exclusive badges, or one Notices button on phones", "leaves out a bad restart once an hour passes without another".

## B05 GUI times are relative

- **Rule:** ordinary timestamps in the website show relative ages ("5m ago", "Requested 3m"), never clock times; the precise time is on hover or in source details. Raw kinds, IDs and timestamps stay out of the banner.
- **Why:** a relative age answers "how long has this been waiting" at a glance, in any time zone.
- **Origin:** 70b0f57c (19 Oct 2026, shared `relativeAge`); banner and issue text b8bb19a6 (6 Dec 2026). Contract: [browser experience](browser-experience.md).
- **Pinned by:** `webapp/src/relative-time.test.tsx`: "distinguishes unknown, future, recent and older dates"; `webapp/src/health-banner.test.tsx`: "shows plain labels and relative times, never raw kinds, IDs or timestamps"; `webapp/src/controller-inbox.test.tsx`: "shows how long ago a message was sent, with the exact time on hover"; `webapp/demo/demo.test.tsx`: "shows how long ago things happened, never a clock time" (queue, Delivery, jobs and job pages of every demo project); `webapp/src/relative-time.test.tsx`: "keeps every other page from writing its own clock times".

## B20 Health has its own tab

- **Rule:** the [Health tab](instance-health.md#access) has a tile for FireController, one for its backups and one for each computer its agents run on, coloured by how it is doing. Backup status shows nowhere else, apart from the notice a backup problem raises. It opens on the worst one, and only the picked one shows below, so a problem always sits under what it belongs to. FireController's issues are grouped by what they are about. They default to open, and All issues and Resolved stay in the URL. An issue has a copyable agent handoff. Resolution needs write access and a note.
- **Why:** the operator can inspect and hand off a fault when the coordinating agent is unavailable.
- **Origin:** the user selected options 1A and 2A on 12 Dec 2026. The tiles: the user, 24 Dec 2026, from three options ("Tiles approved"), after saying of an earlier look that "I can't tell who they relate to". Backups: the user, 25 Dec 2026, from before and after pictures, instead of a line at the bottom of every page.
- **Pinned by:** `webapp/src/health-page.test.tsx` checks the tiles, backups among them, visibility in any project, URL filters, details, handoff and writer controls.

## B25 Optional review facts sit below the desktop slots

- **Rule:** the desktop [review fact strip](browser-experience.md#default-delivery-homepage) gives optional content full-width lines below the slots and keeps Diff, CI and Merge aligned across rows.
- **Why:** an observation on one row should leave its PR facts aligned with the rest of the queue.
- **Origin:** 3d76ddd50 (13 Dec 2026).
- **Pinned by:** `webapp/scripts/fact-strip-align.mjs`, run by `make browser-smoke`: measures the built layout in Chromium with and without optional facts.

## B44 Every row of the desktop review queue starts with a status

- **Rule:** in a window at least 1200 CSS pixels wide, each strip in the [review queue](next-reviews.md) starts with a status of one width: **Review queue** on an ordinary open PR, or what replaces it, such as **Review closed** or **Merged** with its age. Narrower windows and phones leave the ordinary one out.
- **Why:** the words repeat what the lanes say, but the strips line up down the page.
- **Origin:** the user, 25 Dec 2026.
- **Pinned by:** `webapp/scripts/fact-strip-align.mjs`, run by `make browser-smoke`: measures the first segment, Diff, CI and Merge after every status; `webapp/src/review-queue-presentation.test.tsx`.

## B52 Back from PR review history resumes the queue's reading position

- **Rule.** A fresh load, reload or explicit link follows the [review queue fragment](browser-experience.md#refresh-and-reading-position). Back and Forward keep the position saved for that history entry.
- **Origin.** The user, 13 Dec 2026.
- **Pinned by.** `TestPackagedBrowserSmoke`, at `review-history-back-scroll` and `reload-head-position`.

## B56 The CI pill uses one required-check window

- **Rule.** The [CI pill](review-ci.md#queue-timing) shows queued time from the observed push and running time from the first required job start. Its estimate uses successful windows from the same required set and gate branch. Thin history omits the estimate. Missing timing evidence leaves the pending label available. The pill retains the branch and fits the existing phone cell.
- **Origin.** The user, 13 Dec 2026.
- **Pinned by.** `TestRequiredCITimingUsesSelectedRequiredJobs`, `TestCITimingUsesRecentDistinctMatchingSamplesAcrossRestart` and the elapsed-time cases in `webapp/src/review-queue-presentation.test.tsx`.

## B57 Delivery and Review queue have separate tabs

- **Rule.** [Delivery](browser-experience.md#default-delivery-homepage) shows worker and job lanes. Review queue opens the standalone queue. Both use the shared project shell, merge-head hero and notices. Existing queue fragments on Delivery redirect to the matching queue position.
- **Origin.** The user, 14 Dec 2026.
- **Pinned by.** `TestPackagedBrowserSmoke` checks navigation and absence of worker lanes on queue reload. The review archive browser fixture checks legacy fragments.

## B119 Delivery puts questions and blocked jobs first

- **Rule.** [Delivery](browser-experience.md#default-delivery-homepage) opens with a dark For you panel for this person's questions, lines connecting blocked jobs to their recorded waits, then active jobs. On a phone the waits follow the questions. On a computer they sit alongside them. Hide the panel when there are no questions to answer. Keep worker lanes and parked jobs reachable.
- **Why.** One answer can unblock several jobs. Nobody should have to maintain a second list of them.
- **Origin.** The user chose option 1 and its Project-style design on 28 Dec 2026.
- **Pinned by.** `TestDeliveryQuestions`, `TestDeliveryQuestionsStayInThisProject`, `TestDeliveryWaitingJobs` and `webapp/src/delivery-focus.test.tsx`. Check the two layouts in Chromium.

## B59 Queue rows keep their height on phones

- **Rule.** After a new commit, each lane keeps the previous head's progress box, dimmed, until the new head's progress arrives. On phones the CI pill drops "Required" and the branch (the hover detail keeps both), and each lane shows only its latest 3 review tiles; the run count and Review history cover the rest. Scroll anchoring stays on.
- **Origin.** The user, 18 Dec 2026 (PR rows jumped on mobile when lane boxes, CI wording and a fourth tile came and went).
- **Pinned by.** `review-progress.test.tsx` (stale box) and the queue strip test in `review-queue-presentation.test.tsx` (CI wording markup). The 3-tile cut is CSS in `review-queue.css`, checked at 390 px with the row-shift fixture replay.

## B60 A queue row and its side panel are one colour

- **Rule.** On a computer, the panel to the left of a queue row has the same background as the row, whatever state the PR is in: open, draft, priority, merged or closed. The state shows in the row's label and rail, not in the panel.
- **Origin.** Ben, 26 Dec 2026 (a closed row was grey with a reddish panel beside it).
- **Pinned by.** `webapp/src/css-source.test.ts`: "gives the queue side panel the background of the row it joins, in every state".

## B61 Sign in opens over the page

- **Rule.** The header's Sign in button opens the sign-in form in the popup the Scheduling editors use, wherever the page is scrolled to, with the cursor in the field. The page behind it stays where it is, Escape or a tap outside closes it, and signing in stays on the same page. A page that needs a sign-in still shows the form in place.
- **Origin.** Ben, 26 Dec 2026 (the form opened at the top of the page, out of sight for anyone further down).
- **Pinned by.** `webapp/src/shared-project.test.tsx`: "opens sign-in over the page at the same friendly address". Placement and focus are checked in a browser.

## B62 Edit popups open as a centered dialog

- **Rule.** Every Scheduling edit popup on a PR row and the queue's Scheduling menu (Pause Reviews, Close, Hosted, CLI, Scheduling) opens as one square-cornered centered dialog over a lightly dimmed page, the same wherever its button sits, on desktop and phones. A PR's dialogs open with a header naming the PR the way its row heading does. The page behind it is locked and does not move. On phones the dialog takes the full width so it fits without an inner scrollbar. Tapping the dimmed page or pressing Escape closes it. In the rounds popup, Save sits right beside the number it saves, whatever state the PR is in, and closing reviews is a quiet link at the foot; nothing saves by itself, because a review can start seconds after the limit goes up. In the others the main button is at the bottom right, and any second button at the bottom left (Ben, 26 Dec 2026).
- **Origin.** The user, 18 Dec 2026 (on phones the anchored popups were cut off or needed inner scrolling depending on where the row sat, and the page could shift).
- **Pinned by.** The dialog markup check in `review-scheduling.test.tsx`. Placement and the scroll lock are CSS and checked at 390x844 and 1440x900 with the queue fixture, buttons near the top and the bottom.

## B63 Pictures and agents' pages open in the same popup

- **Rule.** A picture or page on a job or question opens in the popup the Scheduling editors use, never over the whole screen: the dimmed page stays visible on every side. It closes with its Close button, Escape or a tap on the dimmed page. A picture opens as large as fits, and a tap on it or on the zoom button enlarges it for small text.
- **Origin.** The user, 25 Dec 2026 (a full-screen viewer looked like being taken somewhere else).
- **Comparing files.** Ben, 28 Dec 2026. [Move through each set](job-files.md#comparing-files) without closing the popup or losing the place in matching pictures. This lets people compare options directly.
- **Pinned by.** The markup check in `job-questions.test.tsx` and the real-browser check `TestPackagedJobFilesBrowser`, at phone and computer size.

## B73 Every part of an inbox card is its own zone

- **Rule.** A card in a person's inbox, and a question on a job page, has a coloured band saying what it holds up, then the job, the question in large type, the messages with the person's own on a tint, and the answer on a tint of its own. The band's colour differs for the whole job, one step, waiting for the agent, a new reply, an agent that couldn't be reached, and settled.
- **Origin.** The user, 23 Dec 2026 (wanted the parts more distinct, and picked "Zones" from three looks).
- **Pinned by.** Nothing can test the look. It is CSS in `webapp/src/job-questions.css`, checked in the demo at 390px and 1280px.

## B76 Every worker has a page, and switching is quick

- **Rule.** Every worker has [a page](browser-guide.md#a-workers-page) with its inbox, jobs and details, and every worker's name on the website opens it. The Inbox tab is only the person's own. From one worker's inbox another is one or two taps away, without going back. The page shows what FireController knows, such as the jobs' last movement, and never asks workers to report a status.
- **Origin.** The user, 24 Dec 2026 ("if I had to go to each worker's inbox via clicking on their worker first, that'll be very annoying"). The order of the list, folding the notices and messaging a worker as yourself were our choices.
- **Pinned by.** `webapp/src/worker-page.test.tsx`; `internal/inbox/worker_inboxes_test.go`: `TestWorkerPageMessagesAndInboxOrder`.

## B84 Agents can look at any page

- **Rule.** A [page picture](page-pictures.md) opens any page of the caller's own project, Settings included, view-only.
- **Origin.** The user, 24 Dec 2026, about pictures ("why the tool wasn't just generically any page").
- **Pinned by.** `internal/pagepicturemodel/model_test.go`; `tools/packagedsmoke/pagepicture_test.go`; `webapp/src/project-settings.test.tsx`.

## B85 The website's pages stay plain

- **Rule.** The PR header is only as tall as its content. Above the review queue, Routed Findings and Review states are one line each until opened, and open major findings show in red. A PR's page hides Routed findings when there are none, and on desktop puts its scheduling buttons in the queue's side column. The Workers page has one line per worker (name and Inbox), with retiring on the worker's own page, which names only what is in the way. Notes say Worker, Job and Phase, by name, and leave out what isn't set. A Health issue is one line, and opens to first seen, last seen, how often and what can be done; with nothing open it says "Nothing is wrong with FireController or its server." Settings shows one section at a time from a side menu with icons and two parts. Long sections are split into titled cards, and each setting says what it does and whether it was changed here. Notes stay out of the navigation. The project's name in the header opens its public page when the project is published, and is plain text when it isn't.
- **Origin.** The user, 23 Dec 2026 (ten style choices: "All approved with recommended"). The Settings menu and cards: the user, 24 Dec 2026, from five looks ("B side menu looks good, I think."). The two folded lines: the user, 24 Dec 2026, from versions of the queue page on a phone. The project's name: the user, 24 Dec 2026 ("I agree with all of the public side things").
- **Pinned by.** `webapp/src/review-routed-findings.test.tsx`, `header-utilities.test.tsx`, `worker-retirement.test.tsx`, `coordination.test.tsx`, `health-page.test.tsx`, `review-operator-settings.test.tsx` and `project-settings.test.tsx`. Header height and the side column are CSS, checked in the demo at 390px and 1440px.

## B86 A phone's tabs are a bar at the bottom

- **Rule.** On a phone the project tabs are a bar that stays at the bottom of the screen: Delivery, Review queue, Workers, Inbox and More. Workers is never behind More, because a worker's page leads to its inbox. On a computer every tab is one click, in one row sorted into groups. The Inbox number and an open Health issue show without opening anything. Where the header keeps the issue in view, Health and More don't repeat it (the user, 25 Dec 2026, for phones and computers). See [Delivery and Project website](browser-experience.md).
- **Origin.** The user, 24 Dec 2026, from three working versions ("Version 3: Bar at the bottom"). They were worried about losing one-click access as tabs were added.
- **Pinned by.** `webapp/src/project-tabs.test.tsx`; `TestPackagedBrowserSmoke` checks the bar at 320px and 390px. The space for the iPhone's home bar and hiding for the keyboard are CSS. Gap: neither is tested on a real iPhone.

## B88 A review's own page is one short card, then its findings

- **Rule.** The page behind a review pill opens with one card: the kind of review and its number ("CodeRabbit Hosted #1"), how it ended, the PR, when it ran, how long, its size, its findings by severity and what was decided. The findings follow straight after, in the same lines the PR's page uses. Warnings about an incomplete or unattributed review show in red at the very top. Commits, source and snapshot stay in a closed Run details below. The explanation of review states is on the main queue pages, not here.
- **Origin.** The user, 24 Dec 2026 ("it's got this weird box square at the top"; picked version 1 of two; "those limits and states should only be on the main queue page").
- **Pinned by.** `webapp/src/review-history.test.tsx`: "opens a review's page with which review it was, how it ended and what it found" and "puts what to doubt about a review above everything else"; `internal/reviews/round_test.go`.

## B89 PR titles open our page, and only the GitHub link opens GitHub

- **Rule.** A PR's title or number opens FireController's own page for it, [everywhere in the private workspace](browser-experience.md#pr-links). On a PR row, GitHub is the mark in the numbered rail, clear on striped rails and easy to tap on a phone. The row has no separate Review history link.
- **Origin.** The user, 23 Dec 2026 (picked the icon in the rail, because it stays put and leaves the title alone).
- **Pinned by.** `webapp/src/review-queue-presentation.test.tsx`: "opens our page from the title and GitHub only from the rail"; `review-hero.test.tsx`; `review-finding-display.test.tsx`. The tap area and the disc are CSS, checked at 390px and 1440px.

## B92 A PR that isn't based on the one before it shows its base in red

- **Rule.** In the review queue, the "Based on PR" text turns red when an open PR isn't based on the PR just before it in its own stack. A stack is either lined up or it isn't: there is no in-between state, and the row says nothing more. A PR into one of the project's watched branches, such as develop, keeps its "Based on PR" text but is never in a stack on that branch's own PR, so it doesn't turn red when it follows another PR or the branch moves on.
- **Origin.** The user, 23 Dec 2026 (had to ask an agent whether #45 was stacked properly). They picked plain red text over longer text, because that hid other details in the strip. Naming the PR before it in the hover text was our choice. Watched branches: the user, 25 Dec 2026 ("sounds good"), after Renovate's PRs into develop showed as a broken stack.
- **Pinned by.** `webapp/src/review-queue-presentation.test.tsx`: "finds open PRs that are not based on the PR just before them in their own stack", "never counts PRs into a long-lived branch as a stack on that branch’s own PR"; `internal/reviews`: `TestPullsIntoWatchedBranchAreNotStackedOnItsOwnPull`, `TestPullsIntoWatchedBranchAreNotStackBreaks`.

## B101 Small numbers have − and + buttons

- **Rule.** The round numbers and other small number boxes have large − and + buttons on phones and computers. On a phone, tapping the number opens the phone's own scroll wheel; on a computer it can be typed. Wide ranges are typed everywhere. See [browser experience](browser-experience.md).
- **Origin.** The user, 23 Dec 2026 (tapping into the number could land in front of it, needed a backspace, and zoomed the page), and 26 Dec 2026 (the box's own arrows were hard to click on a computer). Which ranges count as small and which numbers the wheel skips were our choices.
- **Pinned by.** `webapp/src/number-field.test.tsx`.

## B103 The public page is published from Settings and checked monthly

- **Rule.** A manager can write, preview, publish and take down a project's [public page](public-site.md#publishing-from-settings) on the website. When nobody has checked its text for over a month, managers see a reminder on the project's first page and in Settings. A shared link shows the project's name and one line only while its page is published.
- **Origin.** The user, 24 Dec 2026 (approved the public side proposals after the pages had stood unchanged since October). Where the reminder shows was our choice.
- **Pinned by.** `internal/publicsite/confirmed_test.go`: `TestPublishingTheSameTextConfirmsIt`, `TestPageTextNamesOnlyPublishedProjects`; `internal/webui/webui_test.go`: `TestSharedLinksNameOnlyPublishedProjects`; `webapp/src/publication-settings.test.tsx`.

## B105 Only Sign out signs other tabs out

- **Rule.** Leaving a project in one tab, by a link, its address or the project switcher, never [signs out another tab](browser-guide.md#connect-and-navigate). Sign out ends every sign-in in the browser, those of projects left earlier included, on the server too: a saved copy of its cookies stops working, while other browsers stay signed in. A sign-in ends after 30 days without use, and lasts at most 90 days, however much it is used. A tab whose sign-in is refused looks once for the same login's other session. If it cannot reconnect, it shows the sign-in form over the public page. It never moves to a different login until someone signs in or out in that tab. A change with an unknown result stays with the login that made it.
- **Origin.** The user, 26 Dec 2026, whose main tabs were signed out after opening public links. The user, 1 Jan 2027, chose 30 days without use instead of 24 hours. How a tab finds its session again, and keeping unknown results apart by login, were our choices.
- **Pinned by.** `internal/server/browser_project_switch_test.go`: `TestBrowserTabsShareOneSessionPerLoginAndProject`, `TestBrowserSignInIsSharedByTabsAndSignOutEndsAll`; `internal/server/browser_signout_test.go`; `internal/core/browser_signout_test.go`; `webapp/src/browser-session.test.ts`; `webapp/src/browser-actions.test.tsx`; `tools/packagedsmoke/project_switch_browser_test.go`; `TestPackagedSessionFailureBrowserSmoke`.

## B106 Visitors can look round, and never see anything private

- **Rule.** A signed-out visitor to a published project sees its real pages, read-only, for each part a manager [switched on](public-site.md#looking-round-as-a-visitor); every switch starts off. Inboxes, messages, questions, health, limits, people, settings, About texts, computers and instructions are never sent. A CLI finding shows only once a commit fixed it. Whoever creates a job says whether visitors see it and can change that later; a job without an answer is hidden, and a manager can hide or show any job. Review pages need a public GitHub repository.
- **Origin.** The user, 24 and 25 Dec 2026 ("my personal preference would be to open up most of it esp since its open source project, with things known excluded like inbox messages"), approved from pictures. On 26 Dec the user agreed that whoever creates a job says whether visitors see it, and that it stays hidden until someone does ("that works if the hint about how to categorise is brief and useful"). The refresh times and the hour's grace when GitHub can't answer were our choices.
- **Pinned by.** `cmd/fcd/visitor_test.go`: `TestVisitorSeesOnlyPublicParts`, `TestVisitorPagesFollowTheirSwitches`, `TestVisitorNeedsAPublicRepository`, `TestSignedInRoutesStillRefuseVisitors`, `TestVisitorSeesAJobOnlyWhileItsAgentAllowsIt`; `internal/jobs`: `TestJobsStayHiddenFromVisitorsUnlessSomeoneSaysOtherwise`; `internal/publicview`: `TestEveryFieldHasARule`; `webapp/src/visitor.test.tsx`.

## B107 The Project page introduces the project

- **Rule.** The [Project page](browser-experience.md#editorial-project-page) is a project's landing page, fit for visitors: a dark panel with the goal, the steps there and live numbers, then light cards that show how far along each area is, then the big pieces of work, and only then the latest changes and current work. The goal, areas and pieces are written by hand and say when they were last updated. The project's coordinator is asked for a look when none has changed for two weeks, or the time set for the project. Everything else on the page is live.
- **Origin.** The user, 25 Dec 2026 ("something that is useful but I think entirely suitable to be public atleast for public repo", "the impressive landing page for a repo", and "allowed to get stale"), who picked the look from pictures: one option's dark panel with another's light area cards. The words for steps and parts, the twelve weeks and the two weeks were our choices.
- **Pinned by.** `internal/projectmap/overview_test.go`; `internal/instancehealth/quiet_reviews_test.go`: `TestProjectReviewReminder`; `cmd/fcd/visitor_test.go`; `webapp/src/project-landing.test.tsx`.

## B111 Show when a Codex worker is out of usage

- **Rule.** Show the remaining usage, reset times and credits on the computer in Health. Tell the sender and anyone waiting for the worker only when a fresh reading confirms the worker is out of usage. Say when usage is expected back if known, and that messages wait and the worker wakes when usage returns. See [Codex usage](computer-health.md#codex-usage).
- **Origin.** The user through the coordinator, 27 Dec 2026. The time limits and history size are implementation choices.
- **Pinned by.** `internal/instancehealth/codex_usage_test.go`, `internal/computers/usage_test.go`, `tools/wake/usage_report_test.go` and `webapp/src/computers.test.tsx`.

## B112 Show Claude usage without spending it

- **Rule.** Show the [last Claude reading](computer-health.md#claude-usage) with its age beside Codex. Use ordinary status line updates or the approved scheduled `claude -p "/usage" --output-format stream-json --verbose` command. Stop scheduled checks and report it if a run uses model tokens. Never start a real chat for usage or hold work on this reading.
- **Origin.** The user, 27 Dec 2026. Scheduled usage-only checks approved 28 Dec 2026.
- **Pinned by.** `tools/wake/claude_report_linux_test.go`, `tools/wake/claude_usage_linux_test.go`, `internal/computers/usage_test.go`, `internal/instancehealth/codex_usage_test.go` and `webapp/src/computers.test.tsx`.

## B115 Reading position and review updates

- **Rule.** Follow the [reading position and change feedback rules](browser-experience.md#refresh-and-reading-position). Show only the top bar until sign-in is known. Open links at the heading, keep the readable queue row in place and outline only the changed tile or status for three seconds.
- **Why.** A sliver of the previous row could pull the reader away. Tinting the whole card obscured what changed.
- **Origin.** Ben, 28 Dec 2026.
- **Pinned by.** `App.connection.test.tsx`, `reading-position.test.ts`, `project-landing.test.tsx`, `loading-highlight.test.tsx` and `tools/packagedsmoke/queue-anchor-layout.mjs`. The complete link and live-update sequence is checked in the demo.

## B116 The demo distinguishes FireController from Lantern

- **Rule.** The [demo](demo.md) bar says “This is a demo of FireController. Lantern is a made-up project.” The word [FireController](https://firedevops.net/firecontroller) links to its product page. Lantern’s header says “Save articles and read them anywhere, even offline.”
- **Why.** Visitors need to know which product they are trying and what the sample project does.
- **Origin.** Ben, 28 Dec 2026.
- **Pinned by.** `webapp/scripts/demo-walk.mjs` checks the bar, both links and Lantern’s header on desktop and phone.

## B117 Failed reads and saves share one way to try again

- **Rule.** Follow [failed reads and saves](browser-experience.md#failed-reads-and-saves). Keep useful content and typed edits, and never silently repeat a save.
- **Origin.** Ben via the coordinator, 28 Dec 2026.
- **Pinned by.** `webapp/src/recovery-notice.test.tsx`, `webapp/src/review-queue-priority.test.tsx` and the message retry in `TestPackagedBrowserSmoke`.

## B118 Desktop project tabs stay below the header

- **Rule.** Keep the project tabs in reach while scrolling on a computer. Follow the [reading position rules](browser-experience.md#refresh-and-reading-position) so links and side panels clear both bars. Phones keep their [bottom bar](#b86-a-phones-tabs-are-a-bar-at-the-bottom).
- **Why.** Changing pages halfway down a long list used to mean scrolling back to the top.
- **Origin.** Ben via the coordinator, 29 Dec 2026.
- **Pinned by.** `webapp/src/header-edge.test.ts` checks the space for one row, wrapped tabs and the switch to a phone. Check the actual positions in the browser.
