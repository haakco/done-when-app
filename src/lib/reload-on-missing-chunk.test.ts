import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { reloadOnMissingChunk } from "./reload-on-missing-chunk";

const fail = () => window.dispatchEvent(new Event("vite:preloadError", { cancelable: true }));

describe("reloadOnMissingChunk", () => {
  let stop = () => {};
  const reload = vi.fn();

  beforeEach(() => {
    reload.mockClear();
    window.sessionStorage.clear();
    window.history.replaceState(null, "", "/meet/run/1");
    stop = reloadOnMissingChunk(window, reload);
  });
  afterEach(() => {
    stop();
  });

  it("reloads once, then lets the error show instead of looping", () => {
    expect(fail()).toBe(false);
    expect(fail()).toBe(true);
    expect(reload).toHaveBeenCalledTimes(1);
  });

  it("keeps a page someone typed on, and reloads after they moved to the next page", () => {
    document.body.dispatchEvent(new Event("input", { bubbles: true }));
    expect(fail()).toBe(true);
    expect(reload).not.toHaveBeenCalled();
    window.history.pushState(null, "", "/meet/summary/1");
    fail();
    expect(reload).toHaveBeenCalledTimes(1);
  });
});
