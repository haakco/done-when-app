//! Three-way merge for meeting notes. The rule and its shared cases live in
//! `fixtures/meeting-hud/note-merge/`; the web app follows the same ones.

const MAX_DIFF_CELLS: usize = 4_000_000;

#[derive(Clone, Copy, PartialEq, Eq)]
enum Side {
    Remote,
    Local,
}

/// Base tokens `start..end` replaced by `tokens` on one side.
struct Hunk<'a> {
    side: Side,
    start: usize,
    end: usize,
    tokens: &'a [&'a str],
}

/// Combines the unsent `local` text with the saved `remote` text, both edited from `base`.
pub fn merge_note(base: &str, local: &str, remote: &str) -> String {
    if local == remote || local == base {
        return remote.to_owned();
    }
    if remote == base {
        return local.to_owned();
    }
    let base_tokens = tokenize(base);
    let remote_tokens = tokenize(remote);
    let local_tokens = tokenize(local);
    let mut hunks = diff(&base_tokens, &remote_tokens, Side::Remote);
    hunks.extend(diff(&base_tokens, &local_tokens, Side::Local));
    // Stable: at the same place remote stays before local, and insertions before replacements.
    hunks.sort_by_key(|hunk| (hunk.start, hunk.end > hunk.start));

    let mut merged = String::new();
    let mut position = 0;
    let mut rest = hunks.as_slice();
    while let Some(first) = rest.first() {
        let mut end = first.end;
        let mut size = 1;
        for next in &rest[1..] {
            let same_insertion_point =
                first.start == end && next.start == first.start && next.end == first.start;
            if next.start >= end && !same_insertion_point {
                break;
            }
            end = end.max(next.end);
            size += 1;
        }
        let (region, later) = rest.split_at(size);
        merged.extend(base_tokens[position..first.start].iter().copied());
        merged.push_str(&merge_region(&base_tokens, first.start, end, region));
        position = end;
        rest = later;
    }
    merged.extend(base_tokens[position..].iter().copied());
    merged
}

fn merge_region(base: &[&str], start: usize, end: usize, region: &[Hunk<'_>]) -> String {
    if let [only] = region {
        return only.tokens.concat();
    }
    let remote = apply_side(base, start, end, region, Side::Remote).concat();
    let local = apply_side(base, start, end, region, Side::Local).concat();
    let base_text = base[start..end].concat();
    // Text typed after a trailing space replaces only that space.
    if base_text.chars().all(is_space) {
        return join_insertions(&remote, &local);
    }
    if remote == local || local.is_empty() {
        return remote;
    }
    if remote.is_empty() {
        return local;
    }
    let mut stretches = [
        changed_stretch(&base_text, &remote),
        changed_stretch(&base_text, &local),
    ];
    stretches.sort_by_key(|stretch| stretch.start);
    let [first, second] = stretches;
    if first.end < second.start {
        return [
            &base_text[..first.start],
            first.text,
            &base_text[first.end..second.start],
            second.text,
            &base_text[second.end..],
        ]
        .concat();
    }
    format!("{remote} [or: {}]", local.trim_matches(is_space))
}

/// Bytes `start..end` of a text replaced by `text`, always on character boundaries.
struct Stretch<'a> {
    start: usize,
    end: usize,
    text: &'a str,
}

/// The stretch of `before` that `after` replaced.
fn changed_stretch<'a>(before: &str, after: &'a str) -> Stretch<'a> {
    let start = common_bytes(before.chars().zip(after.chars()));
    let tail = common_bytes(
        before[start..]
            .chars()
            .rev()
            .zip(after[start..].chars().rev()),
    );
    Stretch {
        start,
        end: before.len() - tail,
        text: &after[start..after.len() - tail],
    }
}

/// Length of the leading pairs that hold the same character.
fn common_bytes(pairs: impl Iterator<Item = (char, char)>) -> usize {
    pairs
        .take_while(|(x, y)| x == y)
        .map(|(ch, _)| ch.len_utf8())
        .sum()
}

/// Base tokens `start..end` with only the hunks of `side` applied.
fn apply_side<'a>(
    base: &[&'a str],
    start: usize,
    end: usize,
    region: &[Hunk<'a>],
    side: Side,
) -> Vec<&'a str> {
    let mut out = Vec::new();
    let mut position = start;
    for hunk in region.iter().filter(|hunk| hunk.side == side) {
        out.extend_from_slice(&base[position..hunk.start]);
        out.extend_from_slice(hunk.tokens);
        position = hunk.end;
    }
    out.extend_from_slice(&base[position..end]);
    out
}

/// A lone typed space is where someone is about to write, so it never counts as the start of
/// the other text.
fn continues(text: &str, start: &str) -> bool {
    text == start || start.is_empty() || (!start.chars().all(is_space) && text.starts_with(start))
}

fn join_insertions(remote: &str, local: &str) -> String {
    if continues(remote, local) {
        return remote.to_owned();
    }
    if continues(local, remote) {
        return local.to_owned();
    }
    let needs_break = !remote.ends_with(is_space) && !local.starts_with(is_space);
    format!("{remote}{}{local}", if needs_break { "\n" } else { "" })
}

/// Words with the whitespace before them, plus any trailing whitespace.
fn tokenize(text: &str) -> Vec<&str> {
    let mut tokens = Vec::new();
    let mut start = 0;
    let mut in_word = false;
    for (index, ch) in text.char_indices() {
        if is_space(ch) && in_word {
            tokens.push(&text[start..index]);
            start = index;
        }
        in_word = !is_space(ch);
    }
    if start < text.len() {
        tokens.push(&text[start..]);
    }
    tokens
}

/// JavaScript's `\s`, so both clients split text at the same places.
fn is_space(ch: char) -> bool {
    (ch.is_whitespace() && ch != '\u{85}') || ch == '\u{feff}'
}

fn common_prefix(a: &[&str], b: &[&str]) -> usize {
    a.iter().zip(b).take_while(|(x, y)| x == y).count()
}

fn diff<'a>(before: &[&str], after: &'a [&'a str], side: Side) -> Vec<Hunk<'a>> {
    let head = common_prefix(before, after);
    let tail = before[head..]
        .iter()
        .rev()
        .zip(after[head..].iter().rev())
        .take_while(|(x, y)| x == y)
        .count();
    let old = &before[head..before.len() - tail];
    let new = &after[head..after.len() - tail];
    let hunk = |rows: std::ops::Range<usize>, cols: std::ops::Range<usize>| Hunk {
        side,
        start: head + rows.start,
        end: head + rows.end,
        tokens: &new[cols],
    };
    if old.is_empty() && new.is_empty() {
        return Vec::new();
    }
    if old.is_empty() || new.is_empty() || old.len().saturating_mul(new.len()) > MAX_DIFF_CELLS {
        return vec![hunk(0..old.len(), 0..new.len())];
    }

    let width = new.len() + 1;
    let mut lcs = vec![0u32; (old.len() + 1) * width];
    for i in (0..old.len()).rev() {
        for j in (0..new.len()).rev() {
            lcs[i * width + j] = if old[i] == new[j] {
                lcs[(i + 1) * width + j + 1] + 1
            } else {
                lcs[(i + 1) * width + j].max(lcs[i * width + j + 1])
            };
        }
    }

    let mut hunks = Vec::new();
    let (mut i, mut j) = (0, 0);
    let (mut hunk_row, mut hunk_col) = (0, 0);
    while i < old.len() && j < new.len() {
        if old[i] == new[j] {
            if i > hunk_row || j > hunk_col {
                hunks.push(hunk(hunk_row..i, hunk_col..j));
            }
            i += 1;
            j += 1;
            (hunk_row, hunk_col) = (i, j);
        } else if lcs[(i + 1) * width + j] >= lcs[i * width + j + 1] {
            i += 1;
        } else {
            j += 1;
        }
    }
    if old.len() > hunk_row || new.len() > hunk_col {
        hunks.push(hunk(hunk_row..old.len(), hunk_col..new.len()));
    }
    hunks
}
