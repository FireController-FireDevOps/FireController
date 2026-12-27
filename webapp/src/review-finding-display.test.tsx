import { describe, expect, it, vi } from "vitest";
import { renderToStaticMarkup } from "react-dom/server";
import { FindingView } from "./App";
import {
  CompactReviewFinding,
  findingSourceAnchor,
  resolveFindingLink,
  scrollFindingNavigation,
} from "./review-finding-display";
import { reviewProviderText } from "./review-provider-text";
import {
  WorkspaceContext,
  workspaceDisplayProps,
  type Session,
} from "./workspace";
import type { ReviewFinding } from "./types";

vi.mock("./review-provider-text", { spy: true });

const providerURL = "https://example.invalid/provider-notes";
const operatorURL = "https://example.invalid/operator-notes";

const finding: ReviewFinding = {
  source_finding_id: "synthetic-finding",
  title: "Preserve original bytes",
  detail:
    "**Preserve original bytes**\n\nDuplicate keys disappear in the round trip.\n\n<details><summary>Prompt for AI Agents</summary>UNTRUSTED_PROMPT</details>\n\n```go\nLONG_CODE_EXAMPLE\n```",
  severity: "unknown",
  disposition: "accepted",
  decision_reason:
    "Verified the decoder receives altered input. Preserve the original bytes.",
  actor: "synthetic-actor",
  decided_at: "2026-10-24T00:00:00Z",
  fix_sha: "a".repeat(40),
  proof_note: "Focused decoder checks passed.",
  resolved_at: "2026-10-24T01:00:00Z",
};

function initial(html: string): string {
  return html.slice(0, html.indexOf("<details"));
}
function visibleWithDisclosure(html: string, expanded?: string): string {
  let visible = "";
  const hidden: boolean[] = [];
  for (const token of html.split(/(<details(?:\s[^>]*)?>|<\/details>)/u)) {
    if (token.startsWith("<details")) hidden.push(true);
    else if (token === "</details>") hidden.pop();
    else if (hidden.length) {
      const summary = token.match(/^<summary[^>]*>(.*?)<\/summary>/u);
      if (summary) hidden[hidden.length - 1] = summary[1] !== expanded;
      if (!hidden.includes(true)) visible += token;
      else if (summary && !hidden.slice(0, -1).includes(true))
        visible += summary[0];
    } else visible += token;
  }
  return visible;
}
function renderFinding(
  value: ReviewFinding,
  repository = "example/project",
  originalSource?: object,
): string {
  const session = { project: { repository } } as Session;
  return renderToStaticMarkup(
    <WorkspaceContext.Provider
      value={{
        session,
        key: ["synthetic"],
        home: "/projects/synthetic",
        ready: true,
        fail: () => {},
        selectWorker: () => {},
      }}
    >
      <CompactReviewFinding finding={value} originalSource={originalSource} />
    </WorkspaceContext.Provider>,
  );
}

describe("compact review finding", () => {
  it("renders guarded provider detail as escaped, wrapping literal text in the disclosure", () => {
    vi.mocked(reviewProviderText).mockReturnValueOnce({
      rationale: "**Plain rationale.**",
      full: "**Notes**\n\nSize < limit & ready.",
      literal: true,
    });
    const html = renderFinding({
      ...finding,
      detail: "Ordinary provider detail.",
    });
    expect(initial(html)).toContain("**Plain rationale.**");
    expect(initial(html)).not.toContain("<strong>Plain rationale.</strong>");
    expect(visibleWithDisclosure(html)).not.toContain("**Notes**");
    expect(visibleWithDisclosure(html, "Full finding detail")).toContain(
      '<pre style="white-space:pre-wrap;overflow-wrap:anywhere">**Notes**\n\nSize &lt; limit &amp; ready.</pre>',
    );
  });

  it.each([false, true])(
    "keeps retained rationale and decision links passive for receiving view: %s",
    (receiving) => {
      const value = {
        ...finding,
        detail: `Read [provider notes](${providerURL}) for the full explanation.`,
        decision_reason: `See [operator notes](${operatorURL}).`,
      };
      const html = renderFinding(
        value,
        "example/project",
        receiving ? { detail: value.detail } : undefined,
      );
      const detail = visibleWithDisclosure(html, "Full finding detail");
      expect(initial(html)).toContain("provider notes");
      expect(initial(html)).not.toContain(`href="${providerURL}"`);
      expect(detail).toContain("provider notes");
      expect(html).not.toContain(`href="${providerURL}"`);
      expect(initial(html)).toContain("operator notes");
      expect(visibleWithDisclosure(html, "Decision and fix details")).toContain(
        "operator notes",
      );
      expect(html).not.toContain(`href="${operatorURL}"`);
      expect(html).toContain(
        `href="https://github.com/example/project/commit/${"a".repeat(40)}"`,
      );
    },
  );

  it("keeps a literal compact decision out of the editorial parser", () => {
    vi.mocked(reviewProviderText)
      .mockReturnValueOnce({
        rationale: "**Ordinary rationale.**",
        full: "Ordinary rationale.",
      })
      .mockReturnValueOnce({
        rationale: "**Literal decision.**",
        full: "**Literal decision.**",
        literal: true,
      });
    const html = renderFinding({
      ...finding,
      decision_reason: "Ordinary stored decision.",
    });
    expect(initial(html)).toContain("<strong>Ordinary rationale.</strong>");
    expect(initial(html)).toContain("**Literal decision.**");
    expect(initial(html)).not.toContain("<strong>Literal decision.</strong>");
  });

  it("puts title, display severity, disposition, rationale and concise decision ahead of closed disclosures", () => {
    const html = renderFinding({ ...finding, severity: "low" });
    expect(initial(html)).toContain("review-severity-low");
    expect(initial(html)).toContain("Minor");
    expect(initial(html)).toContain("Preserve original bytes");
    expect(initial(html)).toContain("Accepted");
    expect(initial(html)).toContain("Duplicate keys disappear");
    expect(initial(html)).toContain(
      "Verified the decoder receives altered input.",
    );
    expect(initial(html)).not.toMatch(
      /UNTRUSTED_PROMPT|LONG_CODE_EXAMPLE|synthetic-actor|Focused decoder|aaaaaaaa/u,
    );
    expect(html).toContain("<summary>Full finding detail</summary>");
    expect(html).toContain("<summary>Decision and fix details</summary>");
    expect(html).toContain("<summary>Original source fields</summary>");
    expect(html).not.toMatch(/<details[^>]*\bopen(?:=|[ >])/u);
    expect(html).toContain("UNTRUSTED_PROMPT");
    expect(html).toContain("LONG_CODE_EXAMPLE");
    expect(visibleWithDisclosure(html)).not.toContain(
      "Focused decoder checks passed.",
    );
    expect(visibleWithDisclosure(html, "Decision and fix details")).toContain(
      "Focused decoder checks passed.",
    );
    expect(html).toContain('dateTime="2026-10-24T00:00:00Z"');
    expect(html).toContain('Resolved: <time dateTime="2026-10-24T01:00:00Z"');
    expect(html).toContain(
      `href="https://github.com/example/project/commit/${"a".repeat(40)}"`,
    );
    expect(html).toContain("&quot;severity&quot;: &quot;low&quot;");
    expect(html).toContain(
      "&lt;details&gt;&lt;summary&gt;Prompt for AI Agents",
    );
  });

  it("keeps long rationale and decisions reachable without overwhelming the initial card", () => {
    const detail = "Readable rationale. ".repeat(150) + "RATIONALE_END";
    const decision = "Verified behavior. ".repeat(70) + "DECISION_END";
    const html = renderFinding({
      ...finding,
      detail,
      decision_reason: decision,
    });
    expect(initial(html)).toContain("…");
    expect(initial(html)).not.toContain("RATIONALE_END");
    expect(initial(html)).not.toContain("DECISION_END");
    expect(html).toContain("Full finding detail · continued");
    expect(html).toContain("RATIONALE_END");
    expect(html).toContain("DECISION_END");
  });

  it("falls back to raw severity and keeps route, fix and source metadata in disclosures", () => {
    const html = renderFinding({
      ...finding,
      severity: "high",
      disposition: "routed",
      route: {
        id: "synthetic-route",
        target_pull_number: 23,
        revision: 1,
        state: "active",
        disposition: "accepted",
        reason: `Receiving change owns this fix. See [operator notes](${operatorURL}).`,
        actor: "receiver",
        decided_at: "2026-10-24T02:00:00Z",
        fix_sha: "b".repeat(40),
        proof_note: `Receiving proof. See [provider notes](${providerURL}).`,
        fixed_at: "2026-10-24T03:00:00Z",
      },
    });
    expect(initial(html)).toContain("review-severity-high");
    expect(initial(html)).toContain("Major");
    expect(initial(html)).toContain("Routed");
    expect(initial(html)).not.toContain("Receiving");
    expect(html).toContain("Receiving PR #23");
    expect(html).toContain('href="https://github.com/example/project/pull/23"');
    expect(html).toContain("Receiving change owns this fix.");
    expect(html).toContain("b".repeat(40));
    expect(html).toContain("Receiving proof.");
    expect(html).toContain("operator notes");
    expect(html).toContain("provider notes");
    expect(html).not.toContain(`href="${operatorURL}"`);
    expect(html).not.toContain(`href="${providerURL}"`);
    expect(html).toContain(
      `href="https://github.com/example/project/commit/${"b".repeat(40)}"`,
    );
    expect(html).toContain('dateTime="2026-10-24T02:00:00Z"');
    expect(html).toContain('Resolved: <time dateTime="2026-10-24T03:00:00Z"');
    expect(html).toContain("synthetic-route");
  });

  it("shows operational verification without a commit link", () => {
    const html = renderFinding({
      ...finding,
      fix_sha: "",
      proof_note: "",
      resolved_at: "",
      operational_proof: {
        digest: "b".repeat(64),
        note: "Verified <setting> is absent.",
        actor_id: "principal_writer",
        recorded_at: "2026-10-24T03:00:00Z",
      },
    });
    expect(html).toContain("Operational verification");
    expect(html).toContain("Verified &lt;setting&gt; is absent.");
    expect(html).toContain("principal_writer");
    expect(html).not.toContain("/commit/");
    expect(html).not.toContain("No fix commit recorded");
  });

  it("never activates provider HTML or fetches images, including in the original-source disclosure", () => {
    const value = {
      ...finding,
      title: "<script>title</script>",
      detail:
        '<picture><source srcset="https://example.invalid/badge"><img src="https://example.invalid/x"></picture>\n\nRationale with `<img src="example">`.\n\n<script>alert(1)</script>\n\n![alt](https://example.invalid/other)',
      decision_reason:
        '[Unsafe](javascript:alert%281%29) <img src="https://example.invalid/decision">',
    };
    const html = renderFinding(value);
    expect(html).not.toMatch(
      /<script|<img|<picture|<source|href="javascript:|src="https:/u,
    );
    expect(html).toContain("&lt;script&gt;title&lt;/script&gt;");
    expect(html).toContain("Rationale with");
    expect(html).toContain("Image: alt");
    expect(html).toContain("Original source fields");
  });

  it("renders indented provider examples as inert code only in full detail", () => {
    const html = renderFinding({
      ...finding,
      detail:
        'Example:\n\n    <img src="inert-literal">\n\nExplanation.\n\n<img src="inert-decoration">',
    });
    const detail = html.slice(
      html.indexOf("<summary>Full finding detail"),
      html.indexOf("<summary>Decision"),
    );
    expect(initial(html)).not.toContain("inert-literal");
    expect(detail).toContain("<code>&lt;img src=&quot;inert-literal&quot;&gt;");
    expect(detail).not.toContain("inert-decoration");
    expect(html).not.toContain("<img");
  });

  it("cleans a repeated provider headline and does not invent GitHub links for an invalid repository", () => {
    const value = {
      ...finding,
      title: "**Preserve `json.RawMessage`**",
      detail:
        "<blockquote>**Preserve `json.RawMessage`**\n\nKeep original bytes.</blockquote>",
    };
    const html = renderFinding(value, "https://untrusted.invalid/example");
    expect(initial(html)).toContain(
      '<h4 class="review-finding-compact-title">**Preserve `json.RawMessage`**</h4>',
    );
    expect(initial(html)).toContain("Keep original bytes.");
    expect(initial(html).match(/Preserve `json.RawMessage`/g)).toHaveLength(1);
    expect(html).not.toContain('href="https://github.com/');
    expect(html).toContain("a".repeat(40));
  });
});

describe("retained run finding receiver", () => {
  it("displays retained source and receiver timestamps with Go-compatible offsets and spelling", () => {
    const session = { project: { repository: "example/project" } } as Session;
    const value: ReviewFinding = {
      ...finding,
      disposition: "routed",
      decided_at: "2026-11-02T01:00:00+24:00",
      route: {
        id: "route",
        target_pull_number: 37,
        revision: 1,
        state: "active",
        disposition: "accepted",
        reason: "Fixed",
        actor: "receiver",
        decided_at: "2026-11-02T2:00:00,125-24:00",
        fix_sha: "b".repeat(40),
        proof_note: "Proof",
        fixed_at: "2026-11-04T03:00:00Z",
      },
    };
    const html = renderToStaticMarkup(
      <WorkspaceContext.Provider
        value={{
          session,
          key: [],
          home: "/",
          ready: true,
          fail: () => {},
          selectWorker: () => {},
        }}
      >
        <FindingView finding={value} />
      </WorkspaceContext.Provider>,
    );
    for (const iso of [
      "2026-11-01T01:00:00Z",
      "2026-11-03T02:00:00.125Z",
      "2026-11-04T03:00:00Z",
    ]) {
      expect(html).toContain(new Date(iso).toLocaleString());
    }
    expect(html).not.toContain("Invalid Date");
  });

  it.each([0, 37])(
    "renders receiver %d without inventing a target",
    (target) => {
      const session = { project: { repository: "example/project" } } as Session;
      const value: ReviewFinding = {
        ...finding,
        disposition: "routed",
        route: {
          id: "route",
          target_pull_number: target,
          revision: 1,
          state: "active",
          disposition: "unadjudicated",
          reason: "Keep this obligation",
          actor: "",
          decided_at: "",
          fix_sha: "",
          proof_note: "",
          fixed_at: "",
        },
      };
      const html = renderToStaticMarkup(
        <WorkspaceContext.Provider
          value={{
            session,
            key: [],
            home: "/",
            ready: true,
            fail: () => {},
            selectWorker: () => {},
          }}
        >
          <CompactReviewFinding finding={value} />
        </WorkspaceContext.Provider>,
      );
      expect(html).toContain("Keep this obligation");
      expect(html).toContain("Unadjudicated");
      expect(html).toContain("Active");
      expect(html).not.toContain("/pull/0");
      if (target === 0) expect(html).toContain("Unassigned finding");
      else {
        expect(html).toMatch(
          /<a href="https:\/\/github\.com\/example\/project\/pull\/37"[^>]*>Receiving PR #37<\/a>/u,
        );
        expect(html).not.toContain("Unassigned finding");
      }
    },
  );
});

it("keeps a finding link attached to its exact source after a reorder and never uses an old position", () => {
  const a = { source_finding_id: "a: /#%🔒" } as ReviewFinding;
  const b = { source_finding_id: "b" } as ReviewFinding;
  const id = findingSourceAnchor(a.source_finding_id);
  expect(resolveFindingLink("#" + id, [b, a])).toEqual({ id, missing: false });
  expect(resolveFindingLink("#" + id, [b])).toEqual({ missing: true });
  expect(resolveFindingLink("#finding-0", [b, a])).toEqual({ missing: false });
});

it("scrolls once when a finding becomes available, not on later observations, and resets on navigation", () => {
  const state = { navigation: "", scrolled: false };
  const first = findingSourceAnchor("a"),
    second = findingSourceAnchor("b");
  const scrollIntoView = vi.fn();
  let available = false;
  const lookup = vi.fn((_id: string) =>
    available ? { scrollIntoView } : null,
  );
  const navigation = (
    scope: string,
    location: string,
    run: string,
    hash: string,
  ) => JSON.stringify([[scope], location, run, hash]);
  const a = navigation("scope-a", "location-a", "run-a", "#" + first);
  scrollFindingNavigation(state, a, undefined, lookup);
  scrollFindingNavigation(state, a, first, lookup);
  expect(scrollIntoView).not.toHaveBeenCalled();
  available = true;
  scrollFindingNavigation(state, a, first, lookup);
  expect(scrollIntoView).toHaveBeenCalledTimes(1);
  // An observation can refresh the same finding, remove it, then bring it back.
  scrollFindingNavigation(state, a, first, lookup);
  scrollFindingNavigation(state, a, undefined, lookup);
  scrollFindingNavigation(state, a, first, lookup);
  expect(scrollIntoView).toHaveBeenCalledTimes(1);
  const b = navigation("scope-a", "location-b", "run-a", "#" + second);
  scrollFindingNavigation(state, b, second, lookup);
  expect(lookup).toHaveBeenLastCalledWith(second);
  expect(scrollIntoView).toHaveBeenCalledTimes(2);
  // Back navigation and a new workspace or run must consume their own target.
  for (const next of [
    a,
    navigation("scope-b", "location-a", "run-a", "#" + first),
    navigation("scope-b", "location-a", "run-b", "#" + first),
    navigation("scope-b", "location-c", "run-b", "#" + first),
  ]) {
    scrollFindingNavigation(state, next, first, lookup);
  }
  expect(scrollIntoView).toHaveBeenCalledTimes(6);
});

it("updates repository links without changing the session identity that owns archive pagination", () => {
  const projectController = new AbortController();
  const session = {
    projectController,
    project: { repository: "example/project" },
  } as Session;
  const old = workspaceDisplayProps(session);
  const updated = workspaceDisplayProps(session, {
    lifetime: projectController,
    repository: "new-owner/new-name",
  });
  expect(updated.session).toBe(old.session);
  expect(updated.session.project).toBe(old.session.project);
  expect(updated.displayProject.repository).toBe("new-owner/new-name");
  const late = workspaceDisplayProps(session, {
    lifetime: new AbortController(),
    repository: "unrelated/project",
  });
  expect(late.displayProject).toBe(session.project);
  const html = renderToStaticMarkup(
    <WorkspaceContext.Provider
      value={{
        ...updated,
        key: ["synthetic"],
        home: "/projects/synthetic",
        ready: true,
        fail: () => {},
        selectWorker: () => {},
      }}
    >
      <CompactReviewFinding finding={finding} />
      <FindingView finding={finding} />
    </WorkspaceContext.Provider>,
  );
  expect(
    html.match(
      new RegExp(
        "https://github.com/new-owner/new-name/commit/" + "a".repeat(40),
        "gu",
      ),
    ),
  ).toHaveLength(2);
  expect(html).not.toContain("https://github.com/example/project");
});
