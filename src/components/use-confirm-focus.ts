import { useEffect, useRef, type RefObject } from "react";

/**
 * Keyboard focus for a question shown in place of the button that asked it: moves to the safe
 * answer when it opens, back to the button when it closes, and Escape gives the safe answer.
 */
export function useConfirmFocus(
  open: boolean,
  onCancel?: () => void,
): {
  readonly safeRef: RefObject<HTMLButtonElement | null>;
  readonly triggerRef: RefObject<HTMLButtonElement | null>;
} {
  const safeRef = useRef<HTMLButtonElement | null>(null);
  const triggerRef = useRef<HTMLButtonElement | null>(null);
  const wasOpenRef = useRef(false);
  const onCancelRef = useRef(onCancel);

  useEffect(() => {
    onCancelRef.current = onCancel;
  }, [onCancel]);

  useEffect(() => {
    if (!open) {
      if (wasOpenRef.current) triggerRef.current?.focus();
      wasOpenRef.current = false;
      return undefined;
    }
    wasOpenRef.current = true;
    safeRef.current?.focus();
    const handleKeyDown = (event: KeyboardEvent): void => {
      if (event.key === "Escape") onCancelRef.current?.();
    };
    document.addEventListener("keydown", handleKeyDown);
    return () => {
      document.removeEventListener("keydown", handleKeyDown);
    };
  }, [open]);

  return { safeRef, triggerRef };
}
