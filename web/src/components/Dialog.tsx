import { useEffect, useId, useRef, type ReactNode } from "react";

interface Props {
  title: string;
  onClose: () => void;
  children: ReactNode;
  className?: string;
  /** False for the session gate, which only closes by signing in. */
  dismissable?: boolean;
}

// Safari, on macOS and iOS, does not focus a button that is clicked or tapped, so the control that opened a dialog is
// not always the focused element. The control last pressed stands in for it then.
let pressed: Element | null = null;
if (typeof document !== "undefined") {
  document.addEventListener("pointerdown", (e) => (pressed = e.target instanceof Element ? e.target.closest("button, a[href], input, select, textarea, summary, [tabindex]") : null), true);
}

/**
 * A modal dialog on the native <dialog> element: it traps focus, makes the
 * page inert, closes on Esc and returns focus to the control that opened it.
 */
export function Dialog({ title, onClose, children, className, dismissable = true }: Props) {
  const ref = useRef<HTMLDialogElement>(null);
  const opener = useRef<Element | null>(null);
  useEffect(() => {
    const d = ref.current;
    if (!d) return;
    opener.current = document.activeElement && document.activeElement !== document.body ? document.activeElement : pressed;
    if (typeof d.showModal === "function") d.showModal();
    else d.setAttribute("open", "");
    // Browsers move focus into a modal dialog themselves; make sure it holds everywhere.
    if (!d.contains(document.activeElement)) d.querySelector<HTMLElement>("input, button, [href], [tabindex]:not([tabindex='-1'])")?.focus();
    return () => {
      if (d.open && typeof d.close === "function") d.close();
      if (opener.current instanceof HTMLElement && opener.current.isConnected) opener.current.focus();
    };
  }, []);
  const titleId = useId();
  return (
    // The backdrop click is a pointer convenience; Esc (onCancel) and the Close button are the keyboard paths.
    // eslint-disable-next-line jsx-a11y/no-noninteractive-element-interactions
    <dialog
      ref={ref}
      className={`dialog${className ? " " + className : ""}`}
      aria-labelledby={titleId}
      onKeyDown={(ev) => {
        // The native cancel event covers Esc in browsers; handle it here too so it also holds where <dialog> is only partly implemented.
        if (ev.code === "Escape") {
          ev.preventDefault();
          if (dismissable) onClose();
        }
      }}
      onCancel={(e) => {
        e.preventDefault();
        if (dismissable) onClose();
      }}
      onClick={(e) => {
        if (dismissable && e.target === ref.current) onClose(); // the backdrop
      }}
    >
      <div className="dialog__panel">
        <div className="dialog__head">
          <h2 id={titleId}>{title}</h2>
          {dismissable ? (
            <button type="button" className="btn btn--quiet" onClick={onClose}>
              Close
            </button>
          ) : null}
        </div>
        {children}
      </div>
    </dialog>
  );
}
