# Ways of working

**In short:** "How do you want to work?" is one question that sets a project up. Each answer fills in the review, restack and branch settings that suit it, and gives the lines for the repository's `AGENTS.md`. The user sees every change before saving, and can change any value now or later.

| Way of working | What it means |
| --- | --- |
| Jobs and messages only (`jobs`) | Agents share jobs and messages. PR reviews are paused; nothing else changes, so switching back is one step. |
| Simple PRs (`simple`) | Each change is one PR into main, reviewed on its own. |
| Stacked PRs (`stacked`) | Big work is split into PRs that build on each other, reviewed and merged in order. |
| Develop first (`develop`) | Agents push finished work to a develop branch, which moves into main in a stack of smaller PRs. |

How much review is a separate choice for the three with PRs: `light`, `standard` or `thorough`. Standard leaves both round settings unset, so the built-in sizes apply. The values and the `AGENTS.md` lines live in one place, `internal/workstylemodel`; the website, the agents' tools and the demo all read them from there.

## Where it is asked

- **Website:** Settings, How you work. A project manager can save; anyone who can open Settings can look.
- **Agents:** the setup guide asks it with `work_style_read` and saves with `work_style_set`, or `fc projects work-style` and `work-style-set`.

## What saving does

- **Reading or picking changes nothing.** A project's settings stay as they are until someone saves. Updating FireController doesn't change them either.
- **The preset isn't stored.** The current one is worked out from the settings: paused or never set up is `jobs`, independent mode is `simple`, stacked mode is `develop` with an integration branch and `stacked` without. The review amount goes by the rounds in force: never more than one is `light`, always two or more is `thorough`, and the rest is `standard`. Values that differ from the closest preset show as "Changed by you".
- **Only what differs is written**, in one step: every change is saved, or none. Settings outside the preset, such as queue sorting or the coordinator feed, are never touched. An existing PR keeps its own rounds; new amounts are for PRs added later.
- **A save must match its preview.** Each read returns a `basis`. If a setting, or the main branch, changed since then, the save is refused with `work_style_changed`.
- **Automatic reviews need a worker** to start as. The website asks for one if none is selected, and only when it turns automatic reviews on.
- **A new project gets its reviews set up** by the first save of a way with PRs, when the operator has marked exactly one capability [`manager_selectable`](review-execution.md#operator-capabilities-and-project-configuration). Otherwise that save is refused with `work_style_reviews_unavailable`, and only `jobs` can be picked.

## The suggestion

FireController looks at the repository on GitHub and suggests one:

1. A `develop`, `dev` or `development` branch with work that isn't in main yet: Develop first.
2. An open PR based on another open PR's branch: Stacked PRs.
3. Neither: Simple PRs. If there are more than 100 open PRs, it saw only the newest 100 and suggests nothing.

It never suggests jobs only. The answer is kept for ten minutes. When GitHub can't be read, there is no suggestion and everything else still works.
