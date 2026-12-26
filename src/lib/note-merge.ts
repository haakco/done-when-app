/**
 * Three-way merge for meeting notes. The rule and its shared cases live in
 * `fixtures/meeting-hud/note-merge/`; the Rust client follows the same ones.
 */

const MAX_DIFF_CELLS = 4_000_000;

/** Base tokens `[start, end)` replaced by `tokens`. */
interface Hunk {
  readonly start: number;
  readonly end: number;
  readonly tokens: readonly string[];
}

interface SidedHunk extends Hunk {
  readonly side: "remote" | "local";
}

function tokenize(text: string): string[] {
  return text.match(/\s*\S+|\s+$/g) ?? [];
}

function diff(before: readonly string[], after: readonly string[]): Hunk[] {
  let head = 0;
  while (head < before.length && head < after.length && before[head] === after[head]) head += 1;
  let tail = 0;
  while (
    tail < before.length - head &&
    tail < after.length - head &&
    before[before.length - 1 - tail] === after[after.length - 1 - tail]
  ) {
    tail += 1;
  }
  const rows = before.length - head - tail;
  const cols = after.length - head - tail;
  if (rows === 0 && cols === 0) return [];
  if (rows === 0 || cols === 0 || rows * cols > MAX_DIFF_CELLS) {
    return [{ start: head, end: head + rows, tokens: after.slice(head, head + cols) }];
  }

  const width = cols + 1;
  const lcs = new Uint32Array((rows + 1) * width);
  const at = (i: number, j: number): number => lcs[i * width + j] ?? 0;
  for (let i = rows - 1; i >= 0; i -= 1) {
    for (let j = cols - 1; j >= 0; j -= 1) {
      lcs[i * width + j] =
        before[head + i] === after[head + j]
          ? at(i + 1, j + 1) + 1
          : Math.max(at(i + 1, j), at(i, j + 1));
    }
  }

  const hunks: Hunk[] = [];
  let hunkRow = 0;
  let hunkCol = 0;
  const closeHunk = (i: number, j: number): void => {
    if (i > hunkRow || j > hunkCol) {
      hunks.push({ start: head + hunkRow, end: head + i, tokens: after.slice(head + hunkCol, head + j) });
    }
  };
  let i = 0;
  let j = 0;
  while (i < rows && j < cols) {
    if (before[head + i] === after[head + j]) {
      closeHunk(i, j);
      i += 1;
      j += 1;
      hunkRow = i;
      hunkCol = j;
    } else if (at(i + 1, j) >= at(i, j + 1)) {
      i += 1;
    } else {
      j += 1;
    }
  }
  closeHunk(rows, cols);
  return hunks;
}

function applyHunks(base: readonly string[], start: number, end: number, hunks: readonly Hunk[]): string[] {
  const out: string[] = [];
  let position = start;
  for (const hunk of hunks) {
    out.push(...base.slice(position, hunk.start), ...hunk.tokens);
    position = hunk.end;
  }
  out.push(...base.slice(position, end));
  return out;
}

/** A lone typed space is where someone is about to write, so it never counts as the start of the other text. */
function continues(text: string, start: string): boolean {
  return text === start || start === "" || (start.trim() !== "" && text.startsWith(start));
}

function joinInsertions(remote: string, local: string): string {
  if (continues(remote, local)) return remote;
  if (continues(local, remote)) return local;
  const needsBreak = !/\s$/.test(remote) && !/^\s/.test(local);
  return `${remote}${needsBreak ? "\n" : ""}${local}`;
}

/** The stretch of `before` that `after` replaced, compared by whole characters and given as string offsets. */
function changedStretch(before: string, after: string): { readonly start: number; readonly end: number; readonly text: string } {
  const old = Array.from(before);
  const now = Array.from(after);
  const shortest = Math.min(old.length, now.length);
  let head = 0;
  while (head < shortest && old[head] === now[head]) head += 1;
  let tail = 0;
  while (tail < shortest - head && old[old.length - 1 - tail] === now[now.length - 1 - tail]) tail += 1;
  return {
    start: old.slice(0, head).join("").length,
    end: old.slice(0, old.length - tail).join("").length,
    text: now.slice(head, now.length - tail).join(""),
  };
}

function mergeRegion(base: readonly string[], start: number, end: number, region: readonly SidedHunk[]): string {
  const [only, ...others] = region;
  if (only && others.length === 0) return only.tokens.join("");
  const remote = applyHunks(base, start, end, region.filter((hunk) => hunk.side === "remote"));
  const local = applyHunks(base, start, end, region.filter((hunk) => hunk.side === "local"));
  const baseText = base.slice(start, end).join("");
  const remoteText = remote.join("");
  const localText = local.join("");
  // Text typed after a trailing space replaces only that space.
  if (baseText.trim() === "") return joinInsertions(remoteText, localText);
  if (remoteText === localText || localText === "") return remoteText;
  if (remoteText === "") return localText;
  const [first, second] = [changedStretch(baseText, remoteText), changedStretch(baseText, localText)].sort(
    (a, b) => a.start - b.start,
  );
  if (first && second && first.end < second.start) {
    return `${baseText.slice(0, first.start)}${first.text}${baseText.slice(first.end, second.start)}${second.text}${baseText.slice(second.end)}`;
  }
  return `${remoteText} [or: ${localText.trim()}]`;
}

/** Combines the unsent `local` text with the saved `remote` text, both edited from `base`. */
export function mergeNote(base: string, local: string, remote: string): string {
  if (local === remote || local === base) return remote;
  if (remote === base) return local;

  const baseTokens = tokenize(base);
  const hunks: SidedHunk[] = [
    ...diff(baseTokens, tokenize(remote)).map((hunk) => ({ ...hunk, side: "remote" as const })),
    ...diff(baseTokens, tokenize(local)).map((hunk) => ({ ...hunk, side: "local" as const })),
  ].sort((a, b) => a.start - b.start || Number(a.end > a.start) - Number(b.end > b.start));

  let merged = "";
  let position = 0;
  let index = 0;
  while (index < hunks.length) {
    const first = hunks[index];
    if (!first) break;
    const region: SidedHunk[] = [first];
    let end = first.end;
    index += 1;
    for (let next = hunks[index]; next; next = hunks[index]) {
      const sameInsertionPoint = first.start === end && next.start === first.start && next.end === first.start;
      if (next.start >= end && !sameInsertionPoint) break;
      region.push(next);
      end = Math.max(end, next.end);
      index += 1;
    }
    merged += baseTokens.slice(position, first.start).join("");
    merged += mergeRegion(baseTokens, first.start, end, region);
    position = end;
  }
  return merged + baseTokens.slice(position).join("");
}

/** Where a caret at `caret` in `before` belongs once the text has become `after`. */
export function moveCaret(before: string, after: string, caret: number): number {
  if (caret === 0 || before === after) return caret;
  const beforeTokens = tokenize(before);
  const afterTokens = tokenize(after);
  let caretToken = 0;
  let tokenStart = 0;
  for (const token of beforeTokens) {
    if (tokenStart + token.length >= caret) break;
    tokenStart += token.length;
    caretToken += 1;
  }

  let shift = 0;
  for (const hunk of diff(beforeTokens, afterTokens)) {
    if (hunk.start > caretToken) break;
    if (caretToken < hunk.end) {
      const own = beforeTokens.slice(hunk.start, hunk.end).join("");
      const change = changedStretch(own, hunk.tokens.join(""));
      const hunkStart = beforeTokens.slice(0, hunk.start).join("").length;
      const offset = caret - hunkStart;
      const newStart = afterTokens.slice(0, hunk.start + shift).join("").length;
      if (offset <= change.start) return newStart + offset;
      const changedEnd = newStart + change.start + change.text.length;
      return offset < change.end ? changedEnd : changedEnd + (offset - change.end);
    }
    shift += hunk.tokens.length - (hunk.end - hunk.start);
  }
  return afterTokens.slice(0, caretToken + shift).join("").length + (caret - tokenStart);
}
