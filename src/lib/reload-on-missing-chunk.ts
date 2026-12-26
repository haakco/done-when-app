const RELOADED_AT_KEY = "done-when:reloaded-at";
const RELOAD_AGAIN_AFTER_MS = 5 * 60_000;

/**
 * A new release removes the page files an open tab still points at. Reload once to pick up the new ones,
 * unless something was typed on this page: then the missing part fails alone and the typing stays.
 */
export function reloadOnMissingChunk(target: Window, reload: () => void): () => void {
  let typedOn: string | null = null;
  const onInput = (): void => {
    typedOn = target.location.pathname;
  };
  const onPreloadError = (event: Event): void => {
    if (typedOn === target.location.pathname) return;
    try {
      const reloadedAt = Number(target.sessionStorage.getItem(RELOADED_AT_KEY));
      if (Date.now() - reloadedAt < RELOAD_AGAIN_AFTER_MS) return;
      target.sessionStorage.setItem(RELOADED_AT_KEY, String(Date.now()));
    } catch {
      return; // Without storage a second failure could not be told from the first.
    }
    event.preventDefault();
    reload();
  };
  target.addEventListener("input", onInput, true);
  target.addEventListener("vite:preloadError", onPreloadError);
  return () => {
    target.removeEventListener("input", onInput, true);
    target.removeEventListener("vite:preloadError", onPreloadError);
  };
}
