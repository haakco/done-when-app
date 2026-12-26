import { useSyncExternalStore } from "react";

const neverChanges = () => () => {};

/**
 * False for the server's page and the browser's first render of it, true from then on. The server knows
 * neither the address fragment nor the reader's clock and time zone, so anything from those waits for this.
 */
export function useHydrated(): boolean {
  return useSyncExternalStore(neverChanges, () => true, () => false);
}
