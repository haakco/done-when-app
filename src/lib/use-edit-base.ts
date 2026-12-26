import { useState } from "react";

/**
 * What an editor works from: the latest version, held still while there are unsaved changes, so a save
 * on another device never replaces what someone is typing.
 */
export function useEditBase<T>(latest: T): { base: T; hold: () => void; release: () => void } {
  const [held, setHeld] = useState<T | null>(null);
  return {
    base: held ?? latest,
    hold: () => { setHeld((current) => current ?? latest); },
    release: () => { setHeld(null); },
  };
}
