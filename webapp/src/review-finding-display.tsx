import { EditorialMarkdown } from "./editorial-markdown";
import {
  reviewMarkdownNeedsLiteral,
  reviewProviderText,
  reviewTextExcerpt,
} from "./review-provider-text";
import { useWorkspace } from "./workspace";
import { githubRepositoryURL } from "./github-links";
import { RelativeTime } from "./relative-time";
import type { ReviewFinding } from "./types";
import "./review-deferred-findings.css";

function label(value: string): string {
  const text = value.replaceAll("_", " ");
  return text.charAt(0).toUpperCase() + text.slice(1);
}

function FindingMarkdown({
  children,
  literal,
  className,
}: {
  children: string;
  literal?: true;
  className?: string;
}) {
  if (literal || reviewMarkdownNeedsLiteral(children)) {
    return (
      <pre
        className={className}
        style={{ whiteSpace: "pre-wrap", overflowWrap: "anywhere" }}
      >
        {children}
      </pre>
    );
  }
  return (
    <EditorialMarkdown compact passiveLinks className={className}>
      {children}
    </EditorialMarkdown>
  );
}

export const severityLabels = {
  critical: "Critical",
  high: "Major",
  medium: "Minor",
  low: "Minor",
  info: "Trivial",
  unknown: "Severity unknown",
} as const;
export const findingSourceAnchor = (sourceID: string) =>
  `finding-source-${Array.from(new TextEncoder().encode(sourceID), (byte) => byte.toString(16).padStart(2, "0")).join("")}`;
export function resolveFindingLink(
  hash: string,
  findings: ReviewFinding[],
): { id?: string; missing: boolean } {
  if (hash.startsWith("#finding-source-")) {
    const target = findings.find(
      (finding) =>
        `#${findingSourceAnchor(finding.source_finding_id)}` === hash,
    );
    return target
      ? { id: findingSourceAnchor(target.source_finding_id), missing: false }
      : { missing: true };
  }
  return { missing: false };
}

// A late or reappearing finding can be scrolled to once for the current
// navigation, but a new review observation is not a new reader intent.
export function scrollFindingNavigation(
  state: { navigation: string; scrolled: boolean },
  navigation: string,
  id: string | undefined,
  lookup: (id: string) => Pick<HTMLElement, "scrollIntoView"> | null,
): void {
  if (state.navigation !== navigation) {
    state.navigation = navigation;
    state.scrolled = false;
  }
  if (state.scrolled || !id) return;
  const target = lookup(id);
  if (!target?.scrollIntoView) return;
  state.scrolled = true;
  target.scrollIntoView();
}

export function CompactReviewFinding({
  finding,
  originalSource,
}: {
  finding: ReviewFinding;
  originalSource?: object;
}) {
  const decisionLabel = originalSource ? "Receiving decision" : "Decision";
  const { session, displayProject = session.project } = useWorkspace();
  const repository = githubRepositoryURL(displayProject.repository);
  const text = reviewProviderText(finding.detail, finding.title);
  const rationale = reviewTextExcerpt(text.rationale, 600);
  const decisionText = reviewProviderText(finding.decision_reason, "");
  const decision = reviewTextExcerpt(decisionText.rationale, 320);
  const severity = finding.severity;
  const severityLabel = severityLabels[severity];
  const route = finding.route;
  const operational = finding.operational_proof;
  const commit = route?.fix_sha ?? finding.fix_sha;
  const proof = route?.proof_note ?? finding.proof_note;
  const resolved = route?.fixed_at ?? finding.resolved_at;
  return (
    <li className="review-finding-compact">
      <div className="review-finding-compact-header">
        <h4 className="review-finding-compact-title">{finding.title}</h4>
        <span className="review-finding-badges">
          <span className={`badge review-severity-${severity}`}>
            {severityLabel}
          </span>
          <span
            className={`badge ${finding.disposition === "deferred" ? "review-disposition-deferred" : "neutral"}`}
          >
            {label(finding.disposition)}
          </span>
        </span>
      </div>
      {rationale.text && (
        <FindingMarkdown
          literal={text.literal}
          className="review-finding-compact-rationale"
        >
          {rationale.text}
        </FindingMarkdown>
      )}
      <div className="review-finding-compact-decision">
        <strong>{decisionLabel}</strong>
        <FindingMarkdown literal={decisionText.literal}>
          {decision.text ||
            (finding.decision_reason.trim()
              ? "Decision details recorded below."
              : "No decision reason recorded.")}
        </FindingMarkdown>
      </div>
      {!!finding.detail && (
        <details className="review-finding-disclosure">
          <summary>
            Full finding detail{rationale.truncated ? " · continued" : ""}
          </summary>
          <FindingMarkdown literal={text.literal}>
            {text.full ||
              "No issue prose remains after provider presentation cleanup. Original source is available below."}
          </FindingMarkdown>
        </details>
      )}
      <details className="review-finding-disclosure review-finding-technical">
        <summary>{decisionLabel} and fix details</summary>
        <FindingMarkdown>
          {finding.decision_reason || "No decision reason recorded."}
        </FindingMarkdown>
        <dl>
          <div>
            <dt>Decision actor</dt>
            <dd>{finding.actor || "Unknown"}</dd>
          </div>
          <div>
            <dt>Decision time</dt>
            <dd>
              {finding.decided_at ? (
                <RelativeTime value={finding.decided_at} />
              ) : (
                "Unknown"
              )}
            </dd>
          </div>
        </dl>
        {route && (
          <section>
            <h5>
              {route.target_pull_number === 0 ? (
                "Unassigned finding"
              ) : repository ? (
                <a
                  href={`${repository}/pull/${route.target_pull_number}`}
                  target="_blank"
                  rel="noopener noreferrer"
                >
                  Receiving PR #{route.target_pull_number}
                </a>
              ) : (
                `Receiving PR #${route.target_pull_number}`
              )}
            </h5>
            <p>
              {label(route.disposition)} · {label(route.state)}
            </p>
            <FindingMarkdown>
              {route.reason || "Awaiting receiving decision."}
            </FindingMarkdown>
            <dl>
              <div>
                <dt>Receiving actor</dt>
                <dd>{route.actor || "Unknown"}</dd>
              </div>
              <div>
                <dt>Receiving decision time</dt>
                <dd>
                  {route.decided_at ? (
                    <RelativeTime value={route.decided_at} />
                  ) : (
                    "Unknown"
                  )}
                </dd>
              </div>
            </dl>
          </section>
        )}
        {operational ? (
          <section>
            <h5>Operational verification</h5>
            <p>{operational.note}</p>
            <dl>
              <div>
                <dt>Recorded by</dt>
                <dd>{operational.actor_id}</dd>
              </div>
              <div>
                <dt>Recorded</dt>
                <dd>
                  <RelativeTime value={operational.recorded_at} />
                </dd>
              </div>
              <div>
                <dt>Evidence digest</dt>
                <dd>
                  <code>{operational.digest}</code>
                </dd>
              </div>
            </dl>
          </section>
        ) : (
          <section>
            <h5>{route ? "Receiving fix proof" : "Fix proof"}</h5>
            {commit ? (
              repository ? (
                <a
                  href={`${repository}/commit/${commit}`}
                  target="_blank"
                  rel="noopener noreferrer"
                >
                  <code>{commit}</code> ↗
                </a>
              ) : (
                <code>{commit}</code>
              )
            ) : (
              <p>
                {route?.disposition === "rejected"
                  ? "Receiving finding rejected; no fix claimed."
                  : route?.disposition === "deferred" ||
                      finding.disposition === "deferred"
                    ? "Deferred: valid but not fixed now; no fix claimed."
                    : "No fix commit recorded."}
              </p>
            )}
            <FindingMarkdown>
              {proof || "No proof note recorded."}
            </FindingMarkdown>
            <p>
              {resolved ? (
                <>
                  Resolved: <RelativeTime value={resolved} />
                </>
              ) : (
                "Resolution time unknown"
              )}
            </p>
          </section>
        )}
      </details>
      <details className="review-finding-disclosure review-finding-raw">
        <summary>Original source fields</summary>
        <pre>{JSON.stringify(originalSource ?? finding, null, 2)}</pre>
      </details>
    </li>
  );
}
