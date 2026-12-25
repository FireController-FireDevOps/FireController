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
  label: ReactNode;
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
    const beside = (event: MouseEvent) => {
      const box = editor?.getBoundingClientRect();
      return (
        event.target === editor &&
        !!box &&
        (event.clientX < box.left || event.clientX > box.right || event.clientY < box.top || event.clientY > box.bottom)
      );
    };
    // A press on the dimmed page targets the dialog itself. It closes on the
    // click, not the press: on a touch screen the click would otherwise land on
    // whatever the dialog covered, such as a tab.
    let pressedBeside = false;
    const outside = (event: PointerEvent) => {
      if (!details.open || !(event.target instanceof Node)) return;
      pressedBeside = beside(event);
      if (event.target !== editor && !details.contains(event.target)) details.open = false;
    };
    const released = (event: MouseEvent) => {
      if (details.open && pressedBeside && beside(event)) details.open = false;
      pressedBeside = false;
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
      onToggle={(event) => {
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
      <summary className={buttonClassName} aria-label={accessibleLabel} title={help}>
        {label}
      </summary>
      <div
        className={['review-scheduling-editor', className].filter(Boolean).join(' ')}
        ref={editorRef}
        popover="manual"
        role="dialog"
        aria-label={typeof heading === 'string' ? `${name}: ${heading}` : name}
      >
        {heading && <header className="review-dialog-pull">{heading}</header>}
        {children}
      </div>
    </details>
  );
}
