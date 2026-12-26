// Which Done When server this page belongs to. On the web that is the page's own origin. The desktop
// app loads its pages from inside the app, so `main.tsx` names the chosen server before the first render.

let desktopHost: string | null = null;

export function setDesktopHost(host: string | null): void {
  desktopHost = host;
}

export function getDesktopHost(): string | null {
  return desktopHost;
}

/** The origin for links people share, e.g. `https://done-when.custd.dev`. */
export function publicOrigin(): string {
  return desktopHost ?? (typeof window === "undefined" ? "" : window.location.origin);
}

export type KeyValueStorage = Pick<Storage, "getItem" | "setItem" | "removeItem">;

/**
 * Storage for this server only: owner links, drafts and unsent changes made on one server are never
 * read, or sent, while the desktop app uses another.
 */
export function hostStorage(storage: Storage): KeyValueStorage {
  const host = desktopHost;
  if (host === null) return storage;
  const scoped = (key: string): string => `${key}@${host}`;
  return {
    getItem: (key) => storage.getItem(scoped(key)),
    setItem: (key, value) => {
      storage.setItem(scoped(key), value);
    },
    removeItem: (key) => {
      storage.removeItem(scoped(key));
    },
  };
}
