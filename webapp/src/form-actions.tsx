import { useState, type ReactNode } from 'react';

/** The row under a form: its buttons, why the main one can't be pressed yet, then how the save went. */
export function FormButtons({
  children,
  reason,
  notice,
}: {
  children: ReactNode;
  /** Why the main button is greyed out, in a few words. */
  reason?: string | false;
  /** An `ActionNotice`, so "Saved" shows beside the button that was pressed. */
  notice?: ReactNode;
}) {
  return (
    <div className="action-buttons">
      {children}
      {reason && <span className="button-reason">{reason}</span>}
      {notice}
    </div>
  );
}

/** A button for something risky: the first tap asks, the second does it. */
export function ConfirmButton({
  label,
  confirm,
  busyLabel,
  action,
  disabled,
  className,
  run,
}: {
  label: string;
  /** What the second tap does, such as "Confirm archive". */
  confirm: string;
  busyLabel: string;
  action: { busy: boolean; locked: boolean; clearNotice?(): void };
  disabled?: boolean;
  className?: string;
  run(): void;
}) {
  const [asked, setAsked] = useState(false);
  const asking = asked || action.locked;
  return (
    <>
      <button
        type="button"
        className={className}
        disabled={disabled || action.locked}
        onClick={(event) => {
          if (!asking) {
            action.clearNotice?.();
            setAsked(true);
          } else if (event.detail < 2) {
            // A double tap on the first button must not count as the answer.
            setAsked(false);
            run();
          }
        }}
      >
        {action.busy ? busyLabel : asking ? confirm : label}
      </button>
      {asking && (
        <button
          type="button"
          disabled={action.locked}
          onClick={() => {
            action.clearNotice?.();
            setAsked(false);
          }}
        >
          Cancel
        </button>
      )}
    </>
  );
}
