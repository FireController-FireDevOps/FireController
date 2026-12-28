import {
  InfiniteQueryObserver,
  QueryClient,
  QueryObserver,
  type QueryKey,
} from "@tanstack/react-query";
import { describe, expect, it, vi } from "vitest";
import { ApiError } from "./api";
import { projectEventTypes } from "./project-event-types";
import {
  isCurrentProjectView,
  isEditorialChainInvalidated,
  refreshEditorialFirstPage,
  refreshProjectMetadata,
  subscribeEditorialInvalidation,
} from "./project-metadata";
import { validMetadataPage } from "./presentation";
import type { ProjectMetadataEvent, ProjectMetadataPage } from "./types";

const key = ["fc", "session", "instance", "project", "worker"];
const page = (
  items: Pick<ProjectMetadataEvent, "event_type" | "resource_id">[],
): ProjectMetadataPage => ({
  items: items.map((item, i) => ({
    ...item,
    revision: 2,
    event_cursor: `cursor_${i}`,
  })),
  event_cursor: "end_cursor",
  has_more: false,
});
function fixture() {
  const client = new QueryClient({
    defaultOptions: {
      queries: { retry: false, staleTime: Infinity, gcTime: Infinity },
    },
  });
  const counts = new Map<string, number>(),
    subscriptions: (() => void)[] = [];
  const add = (suffix: QueryKey, active = true, prefix: QueryKey = key) => {
    const queryKey = [...prefix, ...suffix],
      id = JSON.stringify(queryKey);
    const queryFn = async () => {
      counts.set(id, counts.get(id)! + 1);
      return "committed";
    };
    counts.set(id, 0);
    // Inactive entries must still be fetchable so a read would reach the counter.
    client.setQueryDefaults(queryKey, { queryFn });
    client.setQueryData(queryKey, "old");
    if (active)
      subscriptions.push(
        new QueryObserver(client, { queryKey, queryFn }).subscribe(() => {}),
      );
    return {
      reads: () => counts.get(id),
      state: () => client.getQueryState(queryKey),
    };
  };
  return {
    client,
    add,
    close: () => {
      subscriptions.forEach((stop) => stop());
      client.clear();
    },
  };
}

describe("live private project views", () => {
  it.each(["policy event", "full replay"] as const)(
    "refreshes only this project’s enrollment defaults on %s",
    async (trigger) => {
      const f = fixture();
      try {
        const suffix = ["settings", "review-enrollment-defaults"];
        const defaults = f.add(suffix);
        const unrelatedSetting = f.add(["settings", "unrelated"]);
        const otherProject = f.add(suffix, true, [
          "fc",
          "session",
          "instance",
          "other",
          "worker",
        ]);
        const signal = new AbortController().signal;
        await refreshProjectMetadata(
          f.client,
          key,
          page([
            { event_type: "reviews.rounds_configured", resource_id: "review" },
          ]),
          signal,
        );
        expect(defaults.reads()).toBe(0);
        const event = page([
          { event_type: "reviews.policy_configured", resource_id: "project" },
        ]);
        await refreshProjectMetadata(
          f.client,
          key,
          trigger === "policy event" ? event : undefined,
          signal,
        );
        expect(defaults.reads()).toBe(1);
        expect(unrelatedSetting.reads()).toBe(0);
        expect(otherProject.reads()).toBe(0);
      } finally {
        f.close();
      }
    },
  );

  it("coalesces job changes into affected active reads without fetching unrelated context or archives", async () => {
    const f = fixture();
    const jobs = f.add(["jobs", "", false, ""]);
    const job = f.add(["job", "job_one"]);
    const checklist = f.add(["checklist-current", "job_one"]);
    const checkpoint = f.add(["checkpoint-latest", "job_one"]);
    const updates = f.add(["job-updates", "job_one", ""]);
    const closedArchive = f.add(["checkpoints", "job_one", ""], false);
    const otherJob = f.add(["job", "other_job"]);
    const notes = f.add([
      "notes",
      { worker_id: "worker_one", include_assigned_jobs: true },
      "",
    ]);
    const inactiveNotes = f.add(
      ["notes", { worker_id: "worker_two", include_assigned_jobs: true }, ""],
      false,
    );
    const inbox = f.add(["inbox", ""]);
    const otherProject = f.add(["jobs", "", false, ""], true, [
      "fc",
      "session",
      "instance",
      "other",
      "worker",
    ]);
    try {
      await refreshProjectMetadata(
        f.client,
        key,
        page([
          { event_type: "job.updated", resource_id: "job_one" },
          { event_type: "job.updated", resource_id: "job_one" },
          { event_type: "job.checkpointed", resource_id: "checkpoint_record" },
          { event_type: "job.checklist_replaced", resource_id: "job_one" },
          { event_type: "job.update_appended", resource_id: "update_record" },
        ]),
        new AbortController().signal,
      );
      for (const query of [jobs, job, checklist, checkpoint, updates, notes])
        expect(query.reads()).toBe(1);
      expect(closedArchive.reads()).toBe(0);
      expect(closedArchive.state()?.isInvalidated).toBe(true);
      expect(inactiveNotes.reads()).toBe(0);
      expect(inactiveNotes.state()?.isInvalidated).toBe(true);
      for (const query of [otherJob, inbox, otherProject])
        expect(query.reads()).toBe(0);
    } finally {
      f.close();
    }
  });

  it("refreshes sibling waits and only the changed authored summary within the current scope", async () => {
    const f = fixture();
    const wait = f.add(["job-waits", "job_waiter", 3]);
    const hiddenWait = f.add(["job-waits", "job_hidden", 4], false);
    const summary = f.add(["job-authored-summary", "job_waiter", 3]);
    const otherSummary = f.add(["job-authored-summary", "job_other", 3]);
    const otherScope = f.add(["job-waits", "job_waiter", 3], true, [
      "fc",
      "session",
      "instance",
      "other",
      "worker",
    ]);
    const signal = new AbortController().signal;
    try {
      await refreshProjectMetadata(
        f.client,
        key,
        page([{ event_type: "job.updated", resource_id: "job_dependency" }]),
        signal,
      );
      expect(wait.reads()).toBe(1);
      expect(hiddenWait.reads()).toBe(0);
      expect(hiddenWait.state()?.isInvalidated).toBe(true);
      expect(summary.reads()).toBe(0);
      await refreshProjectMetadata(
        f.client,
        key,
        page([
          { event_type: "job.summary_replaced", resource_id: "job_waiter" },
        ]),
        signal,
      );
      expect(summary.reads()).toBe(1);
      expect(otherSummary.reads()).toBe(0);
      expect(wait.reads()).toBe(1);
      await refreshProjectMetadata(
        f.client,
        key,
        page([{ event_type: "coordination.imported", resource_id: "project" }]),
        signal,
      );
      await refreshProjectMetadata(f.client, key, undefined, signal);
      expect(wait.reads()).toBe(3);
      expect(summary.reads()).toBe(3);
      expect(otherSummary.reads()).toBe(2);
      expect(otherScope.reads()).toBe(0);
      expect(otherScope.state()?.isInvalidated).toBe(false);
    } finally {
      f.close();
    }
  });

  it.each([
    ["job-waits", "job.updated", "job_dependency"],
    ["job-authored-summary", "job.summary_replaced", "job_panel"],
    ["job-waits", "coordination.imported", "project"],
    ["job-authored-summary", "coordination.imported", "project"],
    ["job-waits", undefined, "project"],
    ["job-authored-summary", undefined, "project"],
    ["changes", "job.summary_replaced", "job_panel"],
    ["changes", undefined, "project"],
  ] as const)(
    "settles %s cancellation during %s only after the panel becomes inactive",
    async (domain, event, id) => {
      for (const stillActive of [false, true]) {
        const f = fixture();
        const queryKey =
          domain === "changes"
            ? [...key, domain]
            : [...key, domain, "job_panel", 3];
        const scope = new AbortController();
        let requests = 0;
        let resolveStarted!: (signal: AbortSignal) => void;
        const started = new Promise<AbortSignal>((resolve) => {
          resolveStarted = resolve;
        });
        const detach = new QueryObserver(f.client, {
          queryKey,
          queryFn: ({ signal }) => {
            if (++requests === 2) resolveStarted(signal);
            return new Promise<string>(() => {});
          },
        }).subscribe(() => {});
        try {
          const refresh = refreshProjectMetadata(
            f.client,
            key,
            event === undefined
              ? undefined
              : page([{ event_type: event, resource_id: id }]),
            scope.signal,
          );
          const completed = refresh.then(
            () => true,
            () => false,
          );
          const querySignal = await started;
          if (stillActive)
            await f.client.cancelQueries({ queryKey, exact: true });
          else detach();
          expect(querySignal.aborted).toBe(true);
          expect(scope.signal.aborted).toBe(false);
          expect(await completed).toBe(!stillActive);
          expect(f.client.getQueryState(queryKey)?.isInvalidated).toBe(true);
        } finally {
          detach();
          f.close();
        }
      }
    },
  );

  it.each(["job-waits", "job-authored-summary", "changes"])(
    "still propagates a terminal failure from %s refresh",
    async (domain) => {
      const f = fixture();
      const queryKey =
        domain === "changes"
          ? [...key, domain]
          : [...key, domain, "job_panel", 3];
      f.client.setQueryData(queryKey, "old");
      const refusal = new ApiError("forbidden", "Access revoked", 403);
      const detach = new QueryObserver(f.client, {
        queryKey,
        queryFn: async () => {
          throw refusal;
        },
      }).subscribe(() => {});
      try {
        await expect(
          refreshProjectMetadata(
            f.client,
            key,
            undefined,
            new AbortController().signal,
          ),
        ).rejects.toBe(refusal);
      } finally {
        detach();
        f.close();
      }
    },
  );

  it("refreshes scoped Jobs and open threads after a coordination import", async () => {
    const f = fixture();
    const jobs = f.add(["jobs", "", false, ""]);
    const thread = f.add(["thread", "conversation_open", ""]);
    const inactive = f.add(["thread", "conversation_closed", ""], false);
    const inbox = f.add(["inbox", ""]);
    const other = f.add(["thread", "conversation_open", ""], true, [
      "fc",
      "session",
      "instance",
      "other",
      "worker",
    ]);
    try {
      await refreshProjectMetadata(
        f.client,
        key,
        page([{ event_type: "coordination.imported", resource_id: "project" }]),
        new AbortController().signal,
      );
      expect(jobs.reads()).toBe(1);
      expect(thread.reads()).toBe(1);
      expect(thread.state()?.data).toBe("committed");
      expect(inactive.reads()).toBe(0);
      expect(inactive.state()?.isInvalidated).toBe(true);
      for (const query of [inbox, other]) {
        expect(query.reads()).toBe(0);
        expect(query.state()?.isInvalidated).toBe(false);
      }
    } finally {
      f.close();
    }
  });

  it("updates worker, note and current review views while preserving captured history and private inbox scope", async () => {
    const f = fixture();
    const workers = f.add(["workers", ""]);
    const pause = f.add(["worker-pause", "worker_one"]);
    const focus = f.add(["worker-primary", "worker_one"]);
    const notes = f.add(["notes", { status: "pending" }, ""]);
    const note = f.add(["note", "note_one"]);
    const current = f.add(["reviews", "current", "queue", ""]);
    const assessment = f.add(["reviews", "policy-assessment", "evidence_one"]);
    const captured = f.add(["reviews", "snapshot_old", "run", "run_one"]);
    const inbox = f.add(["inbox", ""]);
    try {
      await refreshProjectMetadata(
        f.client,
        key,
        page([
          { event_type: "workers.created", resource_id: "worker_two" },
          { event_type: "worker.pause_changed", resource_id: "worker_one" },
          {
            event_type: "worker.primary_job_changed",
            resource_id: "worker_one",
          },
          { event_type: "note.updated", resource_id: "note_one" },
          { event_type: "review.observed", resource_id: "snapshot_new" },
          { event_type: "reviews.policy_configured", resource_id: "project" },
          {
            event_type: "review.evidence.finalized",
            resource_id: "evidence_one",
          },
        ]),
        new AbortController().signal,
      );
      for (const query of [
        workers,
        pause,
        focus,
        notes,
        note,
        current,
        assessment,
      ])
        expect(query.reads()).toBe(1);
      for (const query of [captured, inbox]) {
        expect(query.reads()).toBe(0);
        expect(query.state()?.isInvalidated).toBe(false);
      }
    } finally {
      f.close();
    }
  });

  it("refreshes active imported job views without crossing into message delivery", async () => {
    const f = fixture();
    const jobs = f.add(["jobs", ""]);
    const progress = f.add(["checkpoints", "job_one", ""]);
    const closed = f.add(["job", "job_closed"], false);
    const inbox = f.add(["inbox", ""]);
    const worker = f.add(["worker", "worker_one"]);
    try {
      await refreshProjectMetadata(
        f.client,
        key,
        page([{ event_type: "coordination.imported", resource_id: "project" }]),
        new AbortController().signal,
      );
      for (const query of [jobs, progress]) expect(query.reads()).toBe(1);
      expect(closed.reads()).toBe(0);
      expect(closed.state()?.isInvalidated).toBe(true);
      for (const query of [inbox, worker]) {
        expect(query.reads()).toBe(0);
        expect(query.state()?.isInvalidated).toBe(false);
      }
    } finally {
      f.close();
    }
  });

  it("resnapshots all mutable domains without opening inactive private bodies or rereading immutable revisions", async () => {
    const f = fixture();
    const active = ["jobs", "workers", "notes", "map"].map((domain) =>
      f.add([domain, ""]),
    );
    const reviews = f.add(["reviews", "current", "queue", ""]);
    const thread = f.add(["thread", "conversation_open", ""]);
    const inactiveThread = f.add(["thread", "conversation_closed", ""], false);
    const otherProjectThread = f.add(
      ["thread", "conversation_open", ""],
      true,
      ["fc", "session", "instance", "other", "worker"],
    );
    const inactiveBody = f.add(["note", "not_open"], false);
    const immutable = f.add(["map-revision", "entry_one", 1]);
    const inbox = f.add(["inbox", ""]);
    try {
      await refreshProjectMetadata(
        f.client,
        key,
        undefined,
        new AbortController().signal,
      );
      for (const query of [...active, reviews, thread])
        expect(query.reads()).toBe(1);
      expect(inactiveBody.reads()).toBe(0);
      expect(inactiveBody.state()?.isInvalidated).toBe(true);
      expect(thread.state()?.data).toBe("committed");
      expect(inactiveThread.reads()).toBe(0);
      expect(inactiveThread.state()?.isInvalidated).toBe(true);
      for (const query of [immutable, inbox, otherProjectThread]) {
        expect(query.reads()).toBe(0);
        expect(query.state()?.isInvalidated).toBe(false);
      }
      const canceled = new AbortController();
      canceled.abort();
      await refreshProjectMetadata(f.client, key, undefined, canceled.signal);
      for (const query of [...active, reviews, thread])
        expect(query.reads()).toBe(1);
    } finally {
      f.close();
    }
  });

  it("refreshes worker delivery after job reassignment, bulk import and full recovery without opening dormant views", async () => {
    const f = fixture();
    const first = f.add(["worker-delivery-console", "worker_one"]);
    const second = f.add(["worker-delivery-console", "worker_two"]);
    const dormant = f.add(["worker-delivery-console", "worker_three"], false);
    const otherProject = f.add(
      ["worker-delivery-console", "worker_one"],
      true,
      ["fc", "session", "instance", "other", "worker"],
    );
    const unrelated = f.add(["inbox", ""]);
    const signal = new AbortController().signal;
    try {
      await refreshProjectMetadata(
        f.client,
        key,
        page([
          { event_type: "job.updated", resource_id: "job_one" },
          { event_type: "job.summary_replaced", resource_id: "job_one" },
          { event_type: "worker.pause_changed", resource_id: "worker_one" },
        ]),
        signal,
      );
      expect(first.reads()).toBe(1);
      expect(second.reads()).toBe(1);
      await refreshProjectMetadata(
        f.client,
        key,
        page([{ event_type: "coordination.imported", resource_id: "project" }]),
        signal,
      );
      expect(first.reads()).toBe(2);
      expect(second.reads()).toBe(2);
      await refreshProjectMetadata(f.client, key, undefined, signal);
      for (const query of [first, second]) {
        expect(query.reads()).toBe(3);
        expect(query.state()?.data).toBe("committed");
      }
      expect(dormant.reads()).toBe(0);
      expect(dormant.state()?.isInvalidated).toBe(true);
      for (const query of [otherProject, unrelated]) {
        expect(query.reads()).toBe(0);
        expect(query.state()?.isInvalidated).toBe(false);
      }
    } finally {
      f.close();
    }
  });

  it("refreshes role briefs on scoped events and full replay without opening inactive or unrelated views", async () => {
    const f = fixture();
    const first = f.add(["worker-role-brief", "worker_one"]);
    const second = f.add(["worker-role-brief", "worker_two"]);
    const inactive = f.add(["worker-role-brief", "worker_three"], false);
    const otherProject = f.add(["worker-role-brief", "worker_one"], true, [
      "fc",
      "session",
      "instance",
      "other",
      "worker",
    ]);
    const otherWorker = f.add(["worker-role-brief", "worker_one"], true, [
      "fc",
      "session",
      "instance",
      "project",
      "other",
    ]);
    const signal = new AbortController().signal;
    try {
      await refreshProjectMetadata(
        f.client,
        key,
        page([
          {
            event_type: "worker.role_brief_changed",
            resource_id: "worker_one",
          },
        ]),
        signal,
      );
      expect(first.reads()).toBe(1);
      expect(second.reads()).toBe(0);
      expect(inactive.state()?.isInvalidated).toBe(false);
      await refreshProjectMetadata(
        f.client,
        key,
        page([{ event_type: "workers.retired", resource_id: "worker_two" }]),
        signal,
      );
      expect(second.reads()).toBe(0);
      await refreshProjectMetadata(f.client, key, undefined, signal);
      expect(first.reads()).toBe(2);
      expect(second.reads()).toBe(1);
      expect(second.state()?.data).toBe("committed");
      expect(inactive.reads()).toBe(0);
      expect(inactive.state()?.isInvalidated).toBe(true);
      for (const unrelated of [otherProject, otherWorker]) {
        expect(unrelated.reads()).toBe(0);
        expect(unrelated.state()?.isInvalidated).toBe(false);
      }
    } finally {
      f.close();
    }
  });

  it.each(["retirement event", "full replay"] as const)(
    "refreshes current role holders only in this project on %s",
    async (trigger) => {
      const f = fixture();
      const roles = f.add(["project-roles"]);
      const inactiveRoles = f.add(["project-roles", "inactive"], false);
      const roleHistory = f.add(["project-role-history", "builder", ""]);
      const inactiveHistory = f.add(
        ["project-role-history", "contact", ""],
        false,
      );
      const otherProjectKey = ["fc", "session", "instance", "other", "worker"];
      const otherProject = f.add(["project-roles"], true, otherProjectKey);
      const otherHistory = f.add(
        ["project-role-history", "builder", ""],
        true,
        otherProjectKey,
      );
      const signal = new AbortController().signal;
      try {
        await refreshProjectMetadata(
          f.client,
          key,
          page([{ event_type: "workers.renamed", resource_id: "worker_one" }]),
          signal,
        );
        expect(roles.reads()).toBe(0);
        await refreshProjectMetadata(
          f.client,
          key,
          trigger === "retirement event"
            ? page([
                { event_type: "workers.retired", resource_id: "worker_one" },
              ])
            : undefined,
          signal,
        );
        expect(roles.reads()).toBe(1);
        expect(roles.state()?.data).toBe("committed");
        expect(inactiveRoles.reads()).toBe(0);
        expect(inactiveRoles.state()?.isInvalidated).toBe(true);
        // A retirement only affects the derived current pointer state. Full
        // replay may have missed an actual role change and must refresh history.
        expect(roleHistory.reads()).toBe(trigger === "full replay" ? 1 : 0);
        expect(inactiveHistory.reads()).toBe(0);
        expect(inactiveHistory.state()?.isInvalidated).toBe(
          trigger === "full replay",
        );
        for (const query of [otherProject, otherHistory]) {
          expect(query.reads()).toBe(0);
          expect(query.state()?.isInvalidated).toBe(false);
        }
      } finally {
        f.close();
      }
    },
  );

  it("refetches only the named delivery console for pause, primary focus and worker retirement events", async () => {
    const f = fixture();
    const target = f.add(["worker-delivery-console", "worker_one"]);
    const other = f.add(["worker-delivery-console", "worker_two"]);
    const inactive = f.add(["worker-delivery-console", "worker_three"], false);
    const signal = new AbortController().signal;
    try {
      await refreshProjectMetadata(
        f.client,
        key,
        page([{ event_type: "note.updated", resource_id: "note_one" }]),
        signal,
      );
      expect(target.reads()).toBe(0);
      for (const [i, event_type] of (
        [
          "worker.pause_changed",
          "worker.primary_job_changed",
          "workers.retired",
        ] as const
      ).entries()) {
        await refreshProjectMetadata(
          f.client,
          key,
          page([{ event_type, resource_id: "worker_one" }]),
          signal,
        );
        expect(target.reads()).toBe(i + 1);
        expect(target.state()?.data).toBe("committed");
      }
      expect(other.reads()).toBe(0);
      expect(other.state()?.isInvalidated).toBe(false);
      await refreshProjectMetadata(
        f.client,
        key,
        page([
          { event_type: "worker.pause_changed", resource_id: "worker_three" },
        ]),
        signal,
      );
      expect(inactive.reads()).toBe(0);
      expect(inactive.state()?.isInvalidated).toBe(true);
      expect(target.reads()).toBe(3);
    } finally {
      f.close();
    }
  });

  it.each([false, true])(
    "ignores first delivery refetch cancellation only after the view leaves (active=%s)",
    async (active) => {
      const f = fixture();
      const scope = new AbortController();
      const queryKey = [...key, "worker-delivery-console", "worker_one"];
      let refetch: (signal: AbortSignal) => void = () => {};
      const started = new Promise<AbortSignal>((resolve) => {
        refetch = resolve;
      });
      let requests = 0;
      const observer = new QueryObserver(f.client, {
        queryKey,
        queryFn: ({ signal }) => {
          if (++requests === 2) refetch(signal);
          return new Promise<string>(() => {});
        },
      });
      const detach = observer.subscribe(() => {});
      const changed = page([
        { event_type: "worker.pause_changed", resource_id: "worker_one" },
      ]);
      try {
        const refresh = refreshProjectMetadata(
          f.client,
          key,
          changed,
          scope.signal,
        );
        const completed = refresh.then(
          () => ({ advanced: true }),
          (error) => ({ advanced: false, error }),
        );
        const fetchSignal = await started;
        if (active) await f.client.cancelQueries({ queryKey, exact: true });
        else detach();
        expect(fetchSignal.aborted).toBe(true);
        expect(scope.signal.aborted).toBe(false);
        expect(await completed).toMatchObject({ advanced: !active });
        expect(f.client.getQueryState(queryKey)?.isInvalidated).toBe(true);
        if (!active) {
          const another = f.add(["worker-delivery-console", "worker_two"]);
          await refreshProjectMetadata(
            f.client,
            key,
            page([
              { event_type: "worker.pause_changed", resource_id: "worker_two" },
            ]),
            scope.signal,
          );
          expect(another.reads()).toBe(1);
        }
      } finally {
        detach();
        f.close();
      }
    },
  );

  it("propagates an actual authorization failure from delivery-console refresh", async () => {
    const f = fixture();
    const queryKey = [...key, "worker-delivery-console", "worker_one"];
    f.client.setQueryData(queryKey, "old");
    const forbidden = new ApiError("forbidden", "Access revoked", 403);
    const detach = new QueryObserver(f.client, {
      queryKey,
      queryFn: async () => {
        throw forbidden;
      },
    }).subscribe(() => {});
    try {
      await expect(
        refreshProjectMetadata(
          f.client,
          key,
          page([
            { event_type: "worker.pause_changed", resource_id: "worker_one" },
          ]),
          new AbortController().signal,
        ),
      ).rejects.toBe(forbidden);
    } finally {
      detach();
      f.close();
    }
  });

  it("binds project-owned resources exactly and keeps ordinary job and worker identifiers strict", () => {
    const projectId = "release.β";
    for (const event_type of [
      "project.presentation_changed",
      "reviews.configured",
      "reviews.policy_configured",
      "reviews.adoption_obligations_imported",
      "coordination.imported",
    ] as const) {
      expect(
        validMetadataPage(
          page([{ event_type, resource_id: projectId }]),
          1,
          projectId,
        ),
      ).toBe(true);
      expect(
        validMetadataPage(
          page([{ event_type, resource_id: "another.project" }]),
          1,
          projectId,
        ),
      ).toBe(false);
      expect(
        validMetadataPage(
          page([{ event_type, resource_id: "another_project" }]),
          1,
          projectId,
        ),
      ).toBe(false);
    }
    expect(
      validMetadataPage(
        page([{ event_type: "job.summary_replaced", resource_id: "job_one" }]),
        1,
        projectId,
      ),
    ).toBe(true);
    for (const event_type of [
      "job.summary_replaced",
      "workers.created",
    ] as const) {
      expect(
        validMetadataPage(
          page([{ event_type, resource_id: projectId }]),
          1,
          projectId,
        ),
      ).toBe(false);
    }
  });

  it("accepts exact retained worker IDs for existing-worker changes with other event validators unchanged", () => {
    const projectId = "project_one";
    const types = [
      "workers.retired",
      "workers.renamed",
      "worker.pause_changed",
      "worker.primary_job_changed",
      "worker.role_brief_changed",
    ] as const;
    const retained = [
      "team?1",
      "team/worker",
      "ops\\west",
      "w".repeat(129),
      "ops\twest",
      "β".repeat(2048),
    ];
    for (const event_type of types) {
      const event = (resource_id: string) => ({ event_type, resource_id });
      expect(
        validMetadataPage(
          page(retained.map(event)),
          retained.length,
          projectId,
        ),
      ).toBe(true);
      expect(
        validMetadataPage(page([event("β".repeat(2049))]), 1, projectId),
      ).toBe(false);
      for (const resource_id of ["", "ops\nwest", "ops\u007fwest", "\uD800"]) {
        expect(
          validMetadataPage(page([event(resource_id)]), 1, projectId),
        ).toBe(false);
      }
    }
    expect(
      validMetadataPage(
        page([{ event_type: "workers.created", resource_id: "team/worker" }]),
        1,
        projectId,
      ),
    ).toBe(false);
    expect(
      validMetadataPage(
        page([{ event_type: "job.updated", resource_id: "team?1" }]),
        1,
        projectId,
      ),
    ).toBe(false);
  });

  it("accepts only the bounded explicit change vocabulary without messages or payloads", () => {
    const complete = page(
      projectEventTypes.map((event_type) => ({
        event_type,
        resource_id: "record_one",
      })),
    );
    expect(
      validMetadataPage(complete, projectEventTypes.length, "record_one"),
    ).toBe(true);
    expect(
      validMetadataPage(
        page([
          {
            event_type: "projects.repository_followed",
            resource_id: "foreign",
          },
        ]),
        1,
        "record_one",
      ),
    ).toBe(false);
    const roundThenJob = page([
      { event_type: "reviews.rounds_configured", resource_id: "42/cli" },
      { event_type: "job.updated", resource_id: "job_one" },
    ]);
    expect(validMetadataPage(roundThenJob, 2, "record_one")).toBe(true);
    expect(
      validMetadataPage(
        page([
          { event_type: "reviews.rounds_configured", resource_id: "42/other" },
        ]),
        1,
        "record_one",
      ),
    ).toBe(false);
    expect(
      validMetadataPage(
        page([{ event_type: "job.updated", resource_id: "42/cli" }]),
        1,
        "record_one",
      ),
    ).toBe(false);
    for (const kind of [
      "message.sent",
      "credentials.revoked",
      "review.cli_preflight",
      "review.future_kind",
    ]) {
      expect(
        validMetadataPage(
          { ...complete, items: [{ ...complete.items[0], event_type: kind }] },
          25,
          "record_one",
        ),
      ).toBe(false);
    }
    expect(
      validMetadataPage(
        {
          ...complete,
          items: [{ ...complete.items[0], payload: { body: "private" } }],
        },
        25,
        "record_one",
      ),
    ).toBe(false);
  });
});

it.each([
  new ApiError("invalid_response", "Editorial response did not decode"),
  new ApiError("deadline_exceeded", "Editorial read exceeded its deadline"),
  new ApiError("forbidden", "Project access ended", 403),
  new ApiError("instance_mismatch", "Server identity changed", 409),
  new ApiError("invalid_binding", "Project binding ended", 400),
])(
  "keeps editorial refresh failures isolated without swallowing session failure: $code",
  async (failure) => {
    const f = fixture();
    const mapEntry = f.add(["map-entry", "entry_one"]);
    const workstream = f.add(["job-workstream", "job_one"]);
    const job = f.add(["job", "job_one"]);
    const queryKey = [...key, "map-editorial"];
    const terminal = [
      "forbidden",
      "instance_mismatch",
      "invalid_binding",
    ].includes(failure.code);
    let reads = 0;
    let available = false;
    f.client.setQueryData(queryKey, {
      pages: ["cached editorial"],
      pageParams: [undefined],
    });
    const editorial = new InfiniteQueryObserver(f.client, {
      queryKey,
      initialPageParam: undefined,
      getNextPageParam: () => undefined,
      queryFn: async () => {
        reads++;
        if (!available) throw failure;
        return "fresh editorial";
      },
    });
    const unsubscribe = editorial.subscribe(() => {});
    try {
      const signal = new AbortController().signal;
      const mapPage = refreshProjectMetadata(
        f.client,
        key,
        page([{ event_type: "map.entry_updated", resource_id: "entry_one" }]),
        signal,
      );
      if (terminal) {
        await expect(mapPage).rejects.toBe(failure);
        expect(mapEntry.reads()).toBe(1);
        expect(workstream.reads()).toBe(1);
      } else {
        await expect(mapPage).resolves.toBeUndefined();
        expect(mapEntry.reads()).toBe(1);
        expect(workstream.reads()).toBe(1);
      }
      expect(f.client.getQueryState(queryKey)).toMatchObject({
        isInvalidated: true,
        error: failure,
        data: { pages: ["cached editorial"], pageParams: [undefined] },
      });
      expect(reads).toBe(1);
      if (!terminal) {
        await refreshProjectMetadata(
          f.client,
          key,
          page([{ event_type: "job.updated", resource_id: "job_one" }]),
          signal,
        );
        expect(job.reads()).toBe(1);
        expect(reads).toBe(1);
        available = true;
        await refreshEditorialFirstPage(f.client, queryKey, signal);
        expect(editorial.getCurrentResult().data?.pages).toEqual([
          "fresh editorial",
        ]);
        expect(f.client.getQueryState(queryKey)?.isInvalidated).toBe(false);
        expect(reads).toBe(2);
      }
    } finally {
      unsubscribe();
      f.close();
    }
  },
);

it("notifies a mounted subscriber while the already-invalidated editorial query is idle", async () => {
  const f = fixture();
  const queryKey = [...key, "map-editorial"];
  const mapKey = [...key, "map", "catalogue"];
  const cached = { pages: [{ cursor: "old-next" }], pageParams: [undefined] };
  f.client.setQueryData(queryKey, cached);
  f.client.setQueryData(mapKey, "Previous catalogue");
  const editor = new InfiniteQueryObserver(f.client, {
    queryKey,
    initialPageParam: undefined as string | undefined,
    getNextPageParam: (row: { cursor: string }) => row.cursor,
    queryFn: async ({ pageParam }) => {
      if (pageParam)
        throw new ApiError(
          "connection_failed",
          "Continuation unavailable",
          503,
        );
      return { cursor: "new-next" };
    },
  });
  const stopEditor = editor.subscribe(() => {});
  let finishCatalogue!: () => void;
  const catalogueHeld = new Promise<void>((resolve) => {
    finishCatalogue = resolve;
  });
  const stopCatalogue = new QueryObserver(f.client, {
    queryKey: mapKey,
    queryFn: async () => {
      await catalogueHeld;
      return "Current catalogue";
    },
  }).subscribe(() => {});
  let observedInvalidation = false;
  const unsubscribe = subscribeEditorialInvalidation(f.client, () => {
    if (
      isEditorialChainInvalidated(f.client, queryKey) &&
      f.client.getQueryState(mapKey)?.fetchStatus === "idle"
    ) {
      observedInvalidation = true;
    }
  });
  try {
    await editor.fetchNextPage();
    expect(editor.getCurrentResult().isFetchNextPageError).toBe(true);
    expect(f.client.getQueryState(queryKey)).toMatchObject({
      fetchStatus: "idle",
      isInvalidated: true,
    });
    expect(observedInvalidation).toBe(false);
    const refresh = refreshProjectMetadata(
      f.client,
      key,
      page([{ event_type: "map.entry_updated", resource_id: "entry_one" }]),
      new AbortController().signal,
    );
    // The refresh marks the existing chain synchronously and must tell the
    // subscriber before the sibling read can emit another cache notification.
    expect(observedInvalidation).toBe(true);
    expect(f.client.getQueryData(queryKey)).toEqual(cached);
    finishCatalogue();
    await refresh;
    expect(isEditorialChainInvalidated(f.client, queryKey)).toBe(false);
    expect(f.client.getQueryData(queryKey)).toEqual({
      pages: [{ cursor: "new-next" }],
      pageParams: [undefined],
    });
  } finally {
    finishCatalogue();
    unsubscribe();
    stopCatalogue();
    stopEditor();
    f.close();
  }
});

it.each([
  new ApiError("forbidden", "Project access ended", 403),
  new ApiError("instance_mismatch", "Server identity changed", 409),
  new ApiError("invalid_binding", "Project binding ended", 400),
])(
  "propagates terminal sibling failure before a further editorial read: $code",
  async (failure) => {
    const f = fixture();
    const mapKey = [...key, "map", "", false, ""];
    const queryKey = [...key, "map-editorial"];
    f.client.setQueryData(mapKey, "Previous catalogue");
    f.client.setQueryData(queryKey, {
      pages: ["Previous editorial"],
      pageParams: [undefined],
    });
    const sibling = new QueryObserver(f.client, {
      queryKey: mapKey,
      queryFn: async () => {
        throw failure;
      },
    });
    let editorialReads = 0;
    const editorial = new InfiniteQueryObserver(f.client, {
      queryKey,
      initialPageParam: undefined,
      getNextPageParam: () => undefined,
      queryFn: async () => {
        editorialReads++;
        return "Fresh editorial";
      },
    });
    const stopSibling = sibling.subscribe(() => {});
    const stopEditorial = editorial.subscribe(() => {});
    try {
      await expect(
        refreshProjectMetadata(
          f.client,
          key,
          page([{ event_type: "map.entry_updated", resource_id: "entry_one" }]),
          new AbortController().signal,
        ),
      ).rejects.toBe(failure);
      expect(editorialReads).toBe(0);
      expect(f.client.getQueryState(queryKey)).toMatchObject({
        isInvalidated: true,
      });
    } finally {
      stopEditorial();
      stopSibling();
      f.close();
    }
  },
);

it.each([
  "route left without data",
  "route left with cache",
  "owning project aborted",
  "editorial still active",
] as const)(
  "distinguishes editorial observer cancellation from owner/active cancellation: %s",
  async (mode) => {
    const f = fixture();
    const mapEntry = f.add(["map-entry", "entry_one"]);
    const workstream = f.add(["job-workstream", "job_one"]);
    const job = f.add(["job", "job_one"]);
    const queryKey = [...key, "map-editorial"];
    const owning = new AbortController();
    const failure = new ApiError("cancelled", "Read was cancelled");
    let activeSignal: AbortSignal | undefined;
    let markStarted!: () => void;
    const started = new Promise<void>((resolve) => {
      markStarted = resolve;
    });
    const cold = mode === "route left without data";
    if (!cold)
      f.client.setQueryData(queryKey, {
        pages: ["previous editorial"],
        pageParams: [undefined],
      });
    let reads = 0;
    const editorial = new InfiniteQueryObserver(f.client, {
      queryKey,
      initialPageParam: undefined,
      getNextPageParam: () => undefined,
      queryFn: ({ signal }) => {
        activeSignal = signal;
        if (++reads === (cold ? 2 : 1)) markStarted();
        return new Promise((_resolve, reject) => {
          activeSignal!.addEventListener("abort", () => reject(failure), {
            once: true,
          });
        });
      },
    });
    const unsubscribe = editorial.subscribe(() => {});
    try {
      const refreshing = refreshProjectMetadata(
        f.client,
        key,
        page([{ event_type: "map.entry_updated", resource_id: "entry_one" }]),
        owning.signal,
      );
      // Attach the rejection handler before canceling the in-flight observer.
      const settled = refreshing.then(
        () => ({ completed: true }),
        (error) => ({ completed: false, error }),
      );
      await started;
      expect(activeSignal?.aborted).toBe(false);
      if (mode === "owning project aborted") owning.abort();
      else if (mode.startsWith("route left")) unsubscribe();
      else
        await f.client.cancelQueries(
          { queryKey, exact: true },
          { revert: false },
        );
      expect(activeSignal?.aborted).toBe(true);
      if (mode.startsWith("route left")) {
        expect(owning.signal.aborted).toBe(false);
        await expect(settled).resolves.toEqual({ completed: true });
        expect(f.client.getQueryState(queryKey)).toMatchObject({
          data: cold
            ? undefined
            : { pages: ["previous editorial"], pageParams: [undefined] },
          isInvalidated: true,
        });
        expect(mapEntry.reads()).toBe(1);
        expect(workstream.reads()).toBe(1);
        await refreshProjectMetadata(
          f.client,
          key,
          page([{ event_type: "job.updated", resource_id: "job_one" }]),
          owning.signal,
        );
        expect(job.reads()).toBe(1);
      } else {
        const result = await settled;
        expect(result.completed).toBe(false);
        if ("error" in result && mode === "owning project aborted")
          expect(result.error).toMatchObject({ code: "cancelled" });
        expect(mapEntry.reads()).toBe(1);
        expect(workstream.reads()).toBe(1);
      }
    } finally {
      unsubscribe();
      f.close();
    }
  },
);

it("replaces an ordinary editorial chain started while a sibling was refreshing", async () => {
  const f = fixture();
  const queryKey = [...key, "map-editorial"];
  const mapKey = [...key, "map", "catalogue"];
  f.client.setQueryData(queryKey, {
    pages: [{ cursor: "continuation" }, {}],
    pageParams: [undefined, "continuation"],
  });
  f.client.setQueryData(mapKey, "old");
  let releaseCatalogue!: () => void;
  const heldCatalogue = new Promise<void>((resolve) => {
    releaseCatalogue = resolve;
  });
  let releaseOrdinary!: () => void;
  const heldOrdinary = new Promise<void>((resolve) => {
    releaseOrdinary = resolve;
  });
  let firstPages = 0;
  let ordinarySignal: AbortSignal | undefined;
  let continuations = 0;
  const editor = new InfiniteQueryObserver(f.client, {
    queryKey,
    initialPageParam: undefined as string | undefined,
    getNextPageParam: (value: { cursor?: string }) => value.cursor,
    queryFn: async ({ pageParam, signal }) => {
      if (pageParam) {
        continuations++;
        return {};
      }
      if (++firstPages === 1) {
        ordinarySignal = signal;
        await heldOrdinary;
      }
      return { cursor: "continuation" };
    },
  });
  const stopEditor = editor.subscribe(() => {});
  const stopCatalogue = new QueryObserver(f.client, {
    queryKey: mapKey,
    queryFn: async () => {
      await heldCatalogue;
      return "new";
    },
  }).subscribe(() => {});
  try {
    const refresh = refreshProjectMetadata(
      f.client,
      key,
      page([{ event_type: "map.entry_updated", resource_id: "entry_one" }]),
      new AbortController().signal,
    );
    await vi.waitFor(() =>
      expect(f.client.getQueryState(mapKey)?.fetchStatus).toBe("fetching"),
    );
    const ordinary = editor.refetch();
    await vi.waitFor(() => expect(ordinarySignal).toBeDefined());
    releaseCatalogue();
    await vi.waitFor(() => expect(ordinarySignal?.aborted).toBe(true));
    await refresh;
    expect(f.client.getQueryData(queryKey)).toEqual({
      pages: [{ cursor: "continuation" }],
      pageParams: [undefined],
    });
    releaseOrdinary();
    await ordinary;
    expect(firstPages).toBe(2);
    expect(continuations).toBe(0);
  } finally {
    releaseCatalogue();
    releaseOrdinary();
    stopCatalogue();
    stopEditor();
    f.close();
  }
});

it("accepts only a verified stable handle or canonical project within the current lifetime", () => {
  const life = new AbortController();
  expect(
    isCurrentProjectView(
      "project_one",
      "/projects/one/jobs/j",
      life,
      life,
      "one",
    ),
  ).toBe(true);
  expect(
    isCurrentProjectView(
      "project_one",
      "/projects/one-other/jobs/j",
      life,
      life,
      "one",
    ),
  ).toBe(false);
  expect(
    isCurrentProjectView(
      "project_one",
      "/projects/one/jobs/j",
      life,
      new AbortController(),
      "one",
    ),
  ).toBe(false);
});

it("refreshes What changed from the exact current-project summary event and metadata recovery only", async () => {
  const f = fixture(),
    changes = f.add(["changes"]),
    other = f.add(["changes"], true, [
      "fc",
      "session",
      "instance",
      "other",
      "worker",
    ]),
    search = f.add(["search", "word", "", ""]);
  const signal = new AbortController().signal;
  try {
    await refreshProjectMetadata(
      f.client,
      key,
      page([{ event_type: "job.updated", resource_id: "job-one" }]),
      signal,
    );
    expect(changes.reads()).toBe(0);
    await refreshProjectMetadata(
      f.client,
      key,
      page([{ event_type: "job.summary_replaced", resource_id: "job-one" }]),
      signal,
    );
    expect(changes.reads()).toBe(1);
    await refreshProjectMetadata(f.client, key, undefined, signal);
    expect(changes.reads()).toBe(2);
    expect(other.reads()).toBe(0);
    // Search uses a derived index which may still be catching up; do not
    // pretend the primary-source event proves its new index generation.
    expect(search.reads()).toBe(0);
  } finally {
    f.close();
  }
});
