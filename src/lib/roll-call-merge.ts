import type { RollCallData } from "./meeting-hud-core";

function key(name: string): string {
  return name.trim().toLowerCase();
}

/** Keeps names either side added, and drops names either side removed. */
function mergeNames(
  base: readonly string[],
  local: readonly string[],
  remote: readonly string[],
): string[] {
  const inBase = new Set(base.map(key));
  const inLocal = new Set(local.map(key));
  const inRemote = new Set(remote.map(key));
  const taken = new Set<string>();
  return [...remote, ...local].filter((name) => {
    const id = key(name);
    if (id === "" || taken.has(id)) return false;
    taken.add(id);
    return inBase.has(id) ? inLocal.has(id) && inRemote.has(id) : true;
  });
}

/** Combines two roll calls edited from the same `base`, name by name. */
export function mergeRollCall(base: RollCallData, local: RollCallData, remote: RollCallData): RollCallData {
  const original = mergeNames(base.original, local.original, remote.original);
  const additional = mergeNames(base.additional, local.additional, remote.additional);
  const present = new Set(mergeNames(base.present, local.present, remote.present).map(key));
  return {
    original,
    present: [...original, ...additional].filter((name) => present.has(key(name))),
    additional,
  };
}
