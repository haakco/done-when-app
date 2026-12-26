# Note merge

`cases.json` holds `{ name, base, local, remote, expected }`. `base` is the note this device last received, `local`
its unsent text, `remote` the note now saved on the server. The web app (`src/lib/note-merge.ts`) and the Rust client
must both give `expected`.

1. If `local == remote` or `local == base`, the answer is `remote`; if `remote == base`, it is `local`.
2. Split text into tokens: each word with the whitespace before it (`\s*\S+`), plus any trailing whitespace.
3. Diff base→local and base→remote. Skip the common first and last tokens, then take the longest common subsequence:
   walk forward, take equal tokens, otherwise drop the base token when `lcs[i+1][j] >= lcs[i][j+1]`, else add the new
   one. Neighbouring changes form one hunk. When the two middles multiply to more than 4,000,000, use one hunk.
4. Hunks touching different base tokens are both applied. An insertion beside a replacement does not overlap it, and an
   insertion comes before a replacement that starts at the same point.
5. Two insertions at the same point: when they are equal, or one starts with all of the other, keep the longer. An
   insertion of only whitespace does not count as such a start: someone is about to write there. Otherwise the whole
   remote text, then the whole local text, with a line break between them only when neither has whitespace there.
6. Overlapping hunks are joined into one region. When its base text is only whitespace, rule 5 applies. Otherwise the
   same result is kept once, and an edit beats a deletion. Next, find the whole characters (code points) each side
   changed in the region's base text: skip the common first ones, then the common last ones. When one side's stretch
   ends before the other's starts, apply both. Anything else is `remote [or: local]`, with the local text trimmed.

Nothing typed is lost. Two people writing at the very same spot can still get words that touch, because the text does
not say whose a shared space is.
