import { useEffect, useRef, type ReactNode } from "react";

/**
 * An inline "are you sure?" that takes keyboard focus when it opens, closes on Escape, and gives
 * focus back to the button with id `returnFocusId`. Focus starts on the panel itself, so a repeated
 * Space or Enter never confirms.
 */
export function ConfirmPanel({
  label,
  className,
  returnFocusId,
  onCancel,
  children,
}: {
  readonly label: string;
  readonly className: string;
  readonly returnFocusId: string;
  readonly onCancel: () => void;
  readonly children: ReactNode;
}) {
  const panelRef = useRef<HTMLDivElement>(null);

  useEffect(() => {
    panelRef.current?.focus();
    return () => {
      if (document.activeElement === null || document.activeElement === document.body) {
        document.getElementById(returnFocusId)?.focus();
      }
    };
  }, [returnFocusId]);

  useEffect(() => {
    const panel = panelRef.current;
    const closeOnEscape = (event: KeyboardEvent): void => {
      if (event.key !== "Escape") return;
      event.preventDefault();
      event.stopPropagation();
      onCancel();
    };
    panel?.addEventListener("keydown", closeOnEscape);
    return () => {
      panel?.removeEventListener("keydown", closeOnEscape);
    };
  }, [onCancel]);

  return (
    <div
      ref={panelRef}
      className={className}
      role="alertdialog"
      aria-label={label}
      tabIndex={-1}
    >
      {children}
    </div>
  );
}
