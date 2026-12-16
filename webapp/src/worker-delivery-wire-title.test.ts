import { describe, expect, it } from "vitest";
import { validWorkerDeliverySnapshot } from "./worker-delivery-wire";

function accepts(title: string, id = "job_fixture") {
  return validWorkerDeliverySnapshot(
    {
      project_id: "project_fixture",
      worker_id: "worker_fixture",
      primary_job_id: "",
      paused: false,
      jobs: [
        { id, title, status: "active", blocker: "", blocker_truncated: false },
      ],
      jobs_have_more: false,
      activity: [],
      activity_has_more: false,
    },
    "project_fixture",
    "worker_fixture",
  );
}

describe("worker delivery title wire parity", () => {
  it.each([
    ["ordinary title", "Ready work"],
    ["BOM is content in Go", "\uFEFF"],
    ["control inside a title remains supported", "Ready\u0085work"],
    ["surrounding space on retained nonempty content", "\u00A0Ready\u0085"],
  ])("accepts %s", (_, title) => {
    expect(accepts(title)).toBe(true);
  });

  it.each([
    ["empty title", ""],
    ["NBSP-only title", "\u00A0"],
    ["NEL-only title", "\u0085"],
    ["mixed Unicode whitespace only", "\u0085\u00A0\t\u2009"],
    ["title over the existing byte bound", "é".repeat(2049)],
  ])("rejects %s", (_, title) => {
    expect(accepts(title)).toBe(false);
  });

  it("keeps the existing job ID surrogate rule independent of title content", () => {
    expect(accepts("\uFEFF", "job_\uD800")).toBe(false);
    expect(accepts("\uFEFF", "job_😀")).toBe(true);
  });
});
