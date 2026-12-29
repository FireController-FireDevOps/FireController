import { useEffect, useLayoutEffect, useRef, type ReactNode } from 'react';
import './review-scheduling.css';

// Scrollbar locking is shared: only one dialog is normally open, but a quick
// switch between two must not unlock the page under the second.
let pageLocks = 0;
function lockPage() {
  const root = document.documentElement;
  if (pageLocks++ === 0) {
    const gutter = window.innerWidth - root.clientWidth;
    root.classList.add('review-dialog-open');
    if (gutter > 0) root.style.paddingRight = `${gutter}px`;
  }
}
function unlockPage() {
  if (pageLocks === 0) return;
  if (--pageLocks === 0) {
    document.documentElement.classList.remove('review-dialog-open');
    document.documentElement.style.paddingRight = '';
  }
}

export type PopupProps = {
  /** Left out when something else on the page opens the popup: it is then open for as long as it is there. */
  label?: ReactNode;
  accessibleLabel?: string;
  help?: string;
  /** Names what the popup is about, above its contents. */
  heading?: ReactNode;
  className?: string;
  buttonClassName?: string;
  children: ReactNode;
  onOpen?(): void;
  onClose?(): void;
};

/** Closes the popup that holds this element, as Escape and a tap outside do. */
export function closePopup(inside: Element) {
  const details = inside.closest<HTMLDetailsElement>('.review-scheduling-menu');
  if (!details) return;
  details.open = false;
  details.querySelector('summary')?.focus();
}

/**
 * The website's one kind of popup: a button that opens a centered dialog over a
 * dimmed, locked page, so it looks and opens the same wherever the button sits.
 */
export function Popup({
  label,
  accessibleLabel,
  help,
  heading,
  className,
  buttonClassName,
  children,
  onOpen,
  onClose,
}: PopupProps) {
  const ref = useRef<HTMLDetailsElement>(null);
  const editorRef = useRef<HTMLDivElement>(null);
  const locked = useRef(false);
  const name = accessibleLabel ?? (typeof label === 'string' ? label : undefined);
  useEffect(() => {
    const details = ref.current;
    const editor = editorRef.current;
    if (!details) return;
    const beside = (event: PointerEvent) => {
      if (event.target !== editor) return event.target instanceof Node && !details.contains(event.target);
      const box = editor?.getBoundingClientRect();
      return (
        !!box &&
        (event.clientX < box.left || event.clientX > box.right || event.clientY < box.top || event.clientY > box.bottom)
      );
    };
    // The dimming lets presses through to the page, so the press that closes the
    // popup must not also follow the link or press the button it lands on.
    let closing = false;
    const outside = (event: PointerEvent) => {
      closing = details.open && beside(event);
      if (closing) details.open = false;
    };
    const released = (event: MouseEvent) => {
      // A click from the keyboard has no detail, and is never part of that press.
      if (closing && event.detail) {
        event.preventDefault();
        event.stopImmediatePropagation();
      }
      closing = false;
    };
    const escape = (event: KeyboardEvent) => {
      if (event.key === 'Escape' && details.open) {
        details.open = false;
        details.querySelector('summary')?.focus();
      }
    };
    document.addEventListener('pointerdown', outside, true);
    document.addEventListener('click', released, true);
    document.addEventListener('keydown', escape);
    return () => {
      document.removeEventListener('pointerdown', outside, true);
      document.removeEventListener('click', released, true);
      document.removeEventListener('keydown', escape);
      if (locked.current) {
        locked.current = false;
        unlockPage();
      }
    };
  }, []);
  // A live refresh can move the row, and the browser hides a dialog whose
  // element moves. Show it again rather than drop what was being entered.
  useLayoutEffect(() => {
    const editor = editorRef.current;
    if (ref.current?.open && editor?.showPopover && !editor.matches(':popover-open')) editor.showPopover();
  });
  return (
    <details
      className="review-scheduling-menu"
      ref={ref}
      open={label === undefined ? true : undefined}
      onToggle={(event) => {
        // A folded section inside the dialog reports its own opening here too.
        if (event.target !== event.currentTarget) return;
        const editor = editorRef.current;
        if (event.currentTarget.open) {
          if (editor?.showPopover && !editor.matches(':popover-open')) editor.showPopover();
          if (!locked.current) {
            locked.current = true;
            lockPage();
          }
          onOpen?.();
        } else {
          if (editor?.hidePopover && editor.matches(':popover-open')) editor.hidePopover();
          if (locked.current) {
            locked.current = false;
            unlockPage();
          }
          onClose?.();
        }
      }}
    >
      <summary hidden={label === undefined} className={buttonClassName} aria-label={accessibleLabel} title={help}>
        {label}
      </summary>
      <div
        className={['review-scheduling-editor', className].filter(Boolean).join(' ')}
        ref={editorRef}
        popover="manual"
        role="dialog"
        aria-label={typeof heading === 'string' ? (name === undefined ? heading : `${name}: ${heading}`) : name}
      >
        {heading && <header className="review-dialog-pull">{heading}</header>}
        {children}
      </div>
    </details>
  );
}
