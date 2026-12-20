import { useEffect, useId, useLayoutEffect, useRef, useState, type ReactNode } from 'react';
import type { ReviewAttemptStatus } from './review-attempt-status';
import { RelativeTime, relativeAge, useMinuteRefresh } from './relative-time';
import { DetailGap, DetailParts } from './detail-separator';

type ReviewAttemptBadgeProps = {
  channel: string;
  status: ReviewAttemptStatus;
  submittedAt?: string;
};

export function ReviewAttemptBadge(props: ReviewAttemptBadgeProps) {
  return (
    <>
      <span className="visually-hidden" role="status">
        {`${props.channel} execution: ${props.status.announcement ?? props.status.text}`}
      </span>
      <ReviewAttemptBadgeContent {...props} />
    </>
  );
}

function ReviewAttemptBadgeContent({ channel, status, submittedAt }: ReviewAttemptBadgeProps) {
  useMinuteRefresh(Boolean(status.activity?.startedAt || status.activity?.evidence || submittedAt));
  const kindClass = status.kind ? `review-attempt-state review-attempt-${status.kind}` : undefined;
  const className = kindClass ? `badge review-channel-position ${kindClass}` : 'badge review-channel-position';
  const cause = status.cause && !/[.!?]$/u.test(status.cause) ? `${status.cause}.` : status.cause;
  if (!status.activity) {
    const requestTime = submittedAt ? `Request acknowledged ${relativeAge(submittedAt)}.` : undefined;
    const description = [cause, requestTime, status.description].filter(Boolean).join(' ') || undefined;
    // Tap opens the same detail a mouse hover shows.
    if (description && !submittedAt)
      return (
        <ReviewLaneDetailsBadge channel={channel} text={status.text} className={kindClass}>
          <span>{description}</span>
        </ReviewLaneDetailsBadge>
      );
    return (
      <span
        className={className}
        title={description}
        aria-label={status.kind ? `${channel} execution: ${status.text}. ${description ?? ''}` : undefined}
      >
        <DetailParts text={status.text} />
        {submittedAt && (
          <>
            <DetailGap />
            <span className="review-detail-soft">
              <RelativeTime value={submittedAt} label="Request acknowledged" />
            </span>
          </>
        )}
      </span>
    );
  }
  const activity = status.activity;
  const evidence = activity.evidence;
  // Elapsed time only from a provider-start signal or acknowledged request.
  const since =
    evidence?.kind === 'cli_process_spawned'
      ? evidence.process_started_at
      : evidence?.kind === 'hosted_check_observed'
        ? evidence.check_started_at
        : evidence?.kind === 'hosted_processing_observed'
          ? evidence.observed_at
          : status.text === 'Requested'
            ? submittedAt
            : undefined;
  const shown = since ? `${status.text} · ${relativeAge(since).replace(/ ago$/u, '')}` : status.text;
  const timing =
    evidence?.kind === 'cli_process_spawned'
      ? { label: 'CLI started', value: evidence.process_started_at }
      : evidence?.kind === 'hosted_check_observed'
        ? { label: 'CodeRabbit check started', value: evidence.check_started_at }
        : evidence?.kind === 'hosted_processing_observed'
          ? { label: 'CodeRabbit activity seen', value: evidence.observed_at }
          : activity.startedAt
            ? { label: 'Preparation began', value: activity.startedAt }
            : undefined;
  return (
    <ReviewLaneDetailsBadge channel={channel} text={shown} className={kindClass}>
      {[...new Set([activity.explanation, cause, status.description].filter(Boolean))].map((detail) => (
        <span key={detail}>{detail}</span>
      ))}
      {timing && (
        <span>
          {timing.label}: <time dateTime={timing.value}>{relativeAge(timing.value)}</time>
        </span>
      )}
    </ReviewLaneDetailsBadge>
  );
}

// Observe an unhandled Escape outside the active badge without claiming the key or moving focus.
export function listenForReviewDetailsEscape(
  target: EventTarget,
  contains: (target: EventTarget | null) => boolean,
  dismiss: () => void,
): () => void {
  const escape = (event: Event) => {
    if ((event as KeyboardEvent).key === 'Escape' && !event.defaultPrevented && !contains(event.target)) dismiss();
  };
  target.addEventListener('keydown', escape);
  return () => target.removeEventListener('keydown', escape);
}

export function ReviewLaneDetailsBadge({
  channel,
  text,
  children,
  className,
}: {
  channel: string;
  text: string;
  children: ReactNode;
  className?: string;
}) {
  const [expanded, setExpanded] = useState(false);
  const [placement, setPlacement] = useState({ left: 8, top: 8, width: 360 });
  const wrapper = useRef<HTMLSpanElement>(null);
  const trigger = useRef<HTMLSpanElement>(null);
  const details = useRef<HTMLSpanElement>(null);
  const closeTimer = useRef<ReturnType<typeof setTimeout> | undefined>(undefined);
  const cancelClose = () => {
    if (closeTimer.current !== undefined) {
      clearTimeout(closeTimer.current);
      closeTimer.current = undefined;
    }
  };
  const detailsID = useId();
  useEffect(() => () => cancelClose(), []);
  useLayoutEffect(() => {
    if (!expanded) return;
    const place = () => {
      const rect = trigger.current?.getBoundingClientRect();
      if (!rect) return;
      const width = Math.max(0, Math.min(360, window.innerWidth - 16));
      const height = details.current?.getBoundingClientRect().height ?? 0;
      const below = rect.bottom + 4;
      const top = below + height <= window.innerHeight - 8 ? below : Math.max(8, rect.top - height - 4);
      setPlacement({ left: Math.max(8, Math.min(rect.left, window.innerWidth - width - 8)), top, width });
    };
    place();
    window.addEventListener('resize', place);
    window.addEventListener('scroll', place, true);
    return () => {
      window.removeEventListener('resize', place);
      window.removeEventListener('scroll', place, true);
    };
  }, [expanded, placement.width]);
  useEffect(() => {
    if (!expanded) return;
    const outside = (event: PointerEvent) => {
      if (event.target instanceof Node && !wrapper.current?.contains(event.target)) setExpanded(false);
    };
    document.addEventListener('pointerdown', outside);
    const stopEscape = listenForReviewDetailsEscape(
      document,
      (target) => target instanceof Node && !!wrapper.current?.contains(target),
      () => {
        cancelClose();
        setExpanded(false);
      },
    );
    return () => {
      document.removeEventListener('pointerdown', outside);
      stopEscape();
    };
  }, [expanded]);
  return (
    <span
      ref={wrapper}
      className="review-activity"
      onPointerEnter={(event) => {
        cancelClose();
        if (event.pointerType === 'mouse') setExpanded(true);
      }}
      onPointerLeave={(event) => {
        if (event.pointerType === 'mouse' && !event.currentTarget.contains(document.activeElement))
          closeTimer.current = setTimeout(() => setExpanded(false), 150);
      }}
      onBlur={(event) => {
        if (!event.currentTarget.contains(event.relatedTarget)) setExpanded(false);
      }}
      onKeyDown={(event) => {
        if (event.key === 'Escape') {
          event.stopPropagation();
          setExpanded(false);
        }
      }}
    >
      <span
        ref={trigger}
        role="button"
        tabIndex={0}
        className={`badge review-channel-position ${className ? `${className} ` : ''}review-activity-label`}
        aria-label={`${channel} execution: ${text}`}
        aria-describedby={detailsID}
        aria-controls={detailsID}
        aria-expanded={expanded}
        onFocus={(event) => {
          cancelClose();
          if (event.currentTarget.matches(':focus-visible')) setExpanded(true);
        }}
        onClick={(event) => {
          event.stopPropagation();
          setExpanded(true);
        }}
        onKeyDown={(event) => {
          if (event.key === 'Enter' || event.key === ' ') {
            event.preventDefault();
            event.stopPropagation();
            setExpanded((value) => !value);
          }
        }}
      >
        <DetailParts text={text} />
      </span>
      <span
        ref={details}
        id={detailsID}
        className="review-activity-details"
        style={placement}
        hidden={!expanded}
        role="tooltip"
      >
        {children}
      </span>
    </span>
  );
}
