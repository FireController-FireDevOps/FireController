import { Link } from 'react-router';
import { DetailGap } from './detail-separator';
import { EditorialMarkdown } from './editorial-markdown';
import { reviewMarkdownNeedsLiteral, reviewProviderText, reviewTextExcerpt } from './review-provider-text';
import { useVisitor, useWorkspace } from './workspace';
import { githubRepositoryURL } from './github-links';
import { RelativeTime } from './relative-time';
import type { ReviewFinding } from './types';
import './review-deferred-findings.css';

function label(value: string): string {
  const text = value.replaceAll('_', ' ');
  return text.charAt(0).toUpperCase() + text.slice(1);
}

export const severityLabels = {
  high: 'Major',
  medium: 'Minor',
  low: 'Minor',
  info: 'Trivial',
  unknown: 'Severity unknown',
};

/** The id of a finding on its review page, from its source identity. An import can change its position. */
export const findingSourceAnchor = (sourceID: string) =>
  `finding-source-${Array.from(new TextEncoder().encode(sourceID), (byte) => byte.toString(16).padStart(2, '0')).join('')}`;

/** The finding a link points to, or that it is no longer in this run. */
export function resolveFindingLink(hash: string, findings: ReviewFinding[]): { id?: string; missing: boolean } {
  if (hash.startsWith('#finding-source-')) {
    const target = findings.find((finding) => `#${findingSourceAnchor(finding.source_finding_id)}` === hash);
    return target ? { id: findingSourceAnchor(target.source_finding_id), missing: false } : { missing: true };
  }
  return { missing: false };
}

// A late or reappearing finding is scrolled to once per reader navigation.
// A refreshed observation is not a new reader intent.
export function scrollFindingNavigation(
  state: { navigation: string; scrolled: boolean },
  navigation: string,
  id: string | undefined,
  lookup: (id: string) => HTMLElement | null,
  scroll: (target: HTMLElement) => void,
): void {
  if (state.navigation !== navigation) {
    state.navigation = navigation;
    state.scrolled = false;
  }
  if (state.scrolled || !id) return;
  const target = lookup(id);
  if (!target) return;
  state.scrolled = true;
  scroll(target);
}

// Medium and low both show as Minor, so they share a rank.
const severityRank = { high: 0, medium: 1, low: 1, info: 2, unknown: 3 };
const dispositionRank = { unadjudicated: 0, routed: 1, accepted: 2, deferred: 3, rejected: 4 };

/** A run's findings in the order people read them: by severity, then by decision, then as recorded. */
export function findingsInReadingOrder(findings: ReviewFinding[]): { finding: ReviewFinding; position: number }[] {
  return findings
    .map((finding, position) => ({ finding, position }))
    .sort(
      ({ finding: a }, { finding: b }) =>
        severityRank[a.display_severity ?? a.severity] - severityRank[b.display_severity ?? b.severity] ||
        dispositionRank[a.disposition] - dispositionRank[b.disposition],
    );
}

function FindingMarkdown({ children, literal, className }: { children: string; literal?: true; className?: string }) {
  if (literal || reviewMarkdownNeedsLiteral(children)) {
    return (
      <pre className={className} style={{ whiteSpace: 'pre-wrap', overflowWrap: 'anywhere' }}>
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

/** What a visitor sees: the finding, how serious it is and its fix. The service leaves out what is private. */
function currentSeverityLabel(finding: ReviewFinding) {
  const current = severityLabels[finding.display_severity ?? finding.severity];
  const original = finding.original_severity && severityLabels[finding.original_severity];
  return original && original !== current ? `${current} (was ${original})` : current;
}

function VisitorFinding({ finding, id, repository }: { finding: ReviewFinding; id?: string; repository?: string }) {
  const severity = finding.display_severity ?? finding.severity;
  const text = reviewProviderText(finding.detail, finding.title);
  const rationale = reviewTextExcerpt(text.rationale, 600);
  const commit = finding.fix_sha;
  const rejected = finding.disposition === 'rejected';
  const open = finding.disposition === 'unadjudicated' || finding.disposition === 'accepted';
  return (
    <li className="review-finding-compact" id={id}>
      <div className="review-finding-compact-header">
        <h4 className="review-finding-compact-title">
          {finding.title || (rejected ? 'Not a real problem' : 'Not fixed yet')}
        </h4>
        <span className="review-finding-badges">
          <span className={`badge review-severity-${severity}`}>{currentSeverityLabel(finding)}</span>
          <span className={`badge ${commit ? 'review-finding-fixed' : 'neutral'}`}>
            {commit ? 'Fixed' : open ? 'Open' : label(finding.disposition)}
          </span>
        </span>
      </div>
      {finding.title ? (
        rationale.text && (
          <FindingMarkdown literal={text.literal} className="review-finding-compact-rationale">
            {rationale.text}
          </FindingMarkdown>
        )
      ) : (
        <p className="review-finding-later">
          {rejected ? 'An agent checked this finding and rejected it.' : 'This finding shows here once it’s fixed.'}
        </p>
      )}
      {!!finding.detail && !!text.full && (
        <details className="review-finding-disclosure">
          <summary>Full finding detail{rationale.truncated ? ' (continued)' : ''}</summary>
          <FindingMarkdown literal={text.literal}>{text.full}</FindingMarkdown>
        </details>
      )}
      {commit && (
        <p className="review-finding-later">
          Fixed in{' '}
          {repository ? (
            <a href={`${repository}/commit/${commit}`} target="_blank" rel="noopener noreferrer">
              {commit.slice(0, 9)} ↗
            </a>
          ) : (
            commit.slice(0, 9)
          )}
        </p>
      )}
    </li>
  );
}

export function CompactReviewFinding({
  finding,
  originalSource,
  id,
}: {
  finding: ReviewFinding;
  originalSource?: object;
  id?: string;
}) {
  const visitor = useVisitor();
  const decisionLabel = originalSource ? 'Receiving decision' : 'Decision';
  const { session, home, repository: currentRepository } = useWorkspace();
  const repository = githubRepositoryURL(currentRepository ?? session.project.repository);
  if (visitor) return <VisitorFinding finding={finding} id={id} repository={repository} />;
  const text = reviewProviderText(finding.detail, finding.title);
  const rationale = reviewTextExcerpt(text.rationale, 600);
  const decisionText = reviewProviderText(finding.decision_reason, '');
  const decision = reviewTextExcerpt(decisionText.rationale, 320);
  const severity = finding.display_severity ?? finding.severity;
  const severityLabel = currentSeverityLabel(finding);
  const route = finding.route;
  const operational = finding.operational_proof;
  const commit = route?.fix_sha ?? finding.fix_sha;
  const proof = route?.proof_note ?? finding.proof_note;
  const resolved = route?.fixed_at ?? finding.resolved_at;
  return (
    <li className="review-finding-compact" id={id}>
      <div className="review-finding-compact-header">
        <h4 className="review-finding-compact-title">{finding.title}</h4>
        <span className="review-finding-badges">
          <span className={`badge review-severity-${severity}`}>{severityLabel}</span>
          <span className={`badge ${finding.disposition === 'deferred' ? 'review-disposition-deferred' : 'neutral'}`}>
            {label(finding.disposition)}
          </span>
        </span>
      </div>
      {rationale.text && (
        <FindingMarkdown literal={text.literal} className="review-finding-compact-rationale">
          {rationale.text}
        </FindingMarkdown>
      )}
      <div className="review-finding-compact-decision">
        <strong>{decisionLabel}</strong>
        <FindingMarkdown literal={decisionText.literal}>
          {decision.text ||
            (finding.decision_reason.trim() ? 'Decision details recorded below.' : 'No decision reason recorded.')}
        </FindingMarkdown>
      </div>
      {finding.severity_reason && (
        <div className="review-finding-compact-decision">
          <strong>Severity change</strong>
          <p>{finding.severity_reason}</p>
        </div>
      )}
      {!!finding.detail && (
        <details className="review-finding-disclosure">
          <summary>Full finding detail{rationale.truncated ? ' (continued)' : ''}</summary>
          <FindingMarkdown literal={text.literal}>
            {text.full ||
              'No issue prose remains after provider presentation cleanup. Original source is available below.'}
          </FindingMarkdown>
        </details>
      )}
      <details className="review-finding-disclosure review-finding-technical">
        <summary>{decisionLabel} and fix details</summary>
        <FindingMarkdown>{finding.decision_reason || 'No decision reason recorded.'}</FindingMarkdown>
        <dl>
          <div>
            <dt>Decision actor</dt>
            <dd>{finding.actor || 'Unknown'}</dd>
          </div>
          <div>
            <dt>Decision time</dt>
            <dd>{finding.decided_at ? <RelativeTime value={finding.decided_at} /> : 'Unknown'}</dd>
          </div>
        </dl>
        {route && (
          <section>
            <h5>
              {route.target_pull_number === 0 ? (
                'Unassigned finding'
              ) : (
                <Link to={`${home}/reviews/pulls/${route.target_pull_number}`}>
                  Receiving PR #{route.target_pull_number}
                </Link>
              )}
            </h5>
            <p>
              {label(route.disposition)}
              <DetailGap />
              {label(route.state)}
            </p>
            <FindingMarkdown>{route.reason || 'Awaiting receiving decision.'}</FindingMarkdown>
            <dl>
              <div>
                <dt>Receiving actor</dt>
                <dd>{route.actor || 'Unknown'}</dd>
              </div>
              <div>
                <dt>Receiving decision time</dt>
                <dd>{route.decided_at ? <RelativeTime value={route.decided_at} /> : 'Unknown'}</dd>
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
            <h5>{route ? 'Receiving fix proof' : 'Fix proof'}</h5>
            {commit ? (
              repository ? (
                <a href={`${repository}/commit/${commit}`} target="_blank" rel="noopener noreferrer">
                  <code>{commit}</code> ↗
                </a>
              ) : (
                <code>{commit}</code>
              )
            ) : (
              <p>
                {route?.disposition === 'rejected'
                  ? 'Receiving finding rejected; no fix claimed.'
                  : route?.disposition === 'deferred' || finding.disposition === 'deferred'
                    ? 'Deferred: real, but for later; no fix claimed.'
                    : 'No fix commit recorded.'}
              </p>
            )}
            <FindingMarkdown>{proof || 'No proof note recorded.'}</FindingMarkdown>
            <p>
              {resolved ? (
                <>
                  Resolved: <RelativeTime value={resolved} />
                </>
              ) : (
                'Resolution time unknown'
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
