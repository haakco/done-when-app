/**
 * Unsent meeting changes: kept on this device until the server has them.
 *
 * Every change has its own storage entry, so tabs never overwrite each other's work and a full
 * browser storage only affects the entry that did not fit. A note or roll call has one entry shared
 * by all tabs; it holds the text and the server revision that text was based on.
 */

import {
  MeetingApiError,
  type AppendEventItemDto,
  type FinishRunRequestDto,
  type MeetingHudApiClient,
  type RatingUpdateDto,
  type RunNoteDto,
  type RunRollCallDto,
  type RunSnapshotDto,
} from "./meeting-hud-api";
import { getDesktopHost } from "../lib/app-host";
import { hashStr, type NoteKind, type RollCallData, type RunNote } from "../lib/meeting-hud-core";
import { mergeNote } from "../lib/note-merge";
import { mergeRollCall } from "../lib/roll-call-merge";

const ENTRY_PREFIX = "done-when:meeting-outbox:";
const LOCK_PREFIX = "done-when:meeting-outbox-send:";
/** The three lists used before every change had its own entry. */
const OLD_QUEUE_KEYS = ["done-when:meeting-pending-ops", "done-when:meeting-parked-ops"] as const;
const OLD_DRAFTS_KEY = "done-when:meeting-note-drafts";
const MAX_CONFLICT_ROUNDS = 5;
const STORAGE_WARNING_TEXT =
  "Browser storage is full or blocked. Unsaved changes are kept in memory until synced — keep this tab open.";

/** A value as the server last gave it to this device; revision 0 means it had none. */
export interface SavedValue<T> {
  readonly revision: number;
  readonly value: T;
}

/** An unsent value and what it was based on. `sent` fingerprints the saves that got no answer. */
interface UnsentEdit<T> {
  readonly base: SavedValue<T>;
  readonly value: T;
  readonly sent?: readonly number[] | undefined;
}

type Merge<T> = (base: T, local: T, remote: T) => T;

interface NoteOp {
  readonly type: "note";
  readonly noteId: string;
  readonly path: string | null;
  readonly kind: NoteKind;
  readonly edit: UnsentEdit<string>;
}

interface RollCallOp {
  readonly type: "rollCall";
  readonly edit: UnsentEdit<RollCallData>;
}

/** Changes that are sent once, exactly as they were made. */
export type OneOffOp =
  | { readonly type: "events"; readonly events: readonly AppendEventItemDto[] }
  | { readonly type: "ratings"; readonly ratings: readonly RatingUpdateDto[] }
  | { readonly type: "finish"; readonly payload: FinishRunRequestDto }
  | { readonly type: "cancel" };

export interface PendingOp {
  readonly opId: string;
  readonly runId: string;
  /** Sending order. */
  readonly order: number;
  /** Who made the change; changes from another account wait for that account. */
  readonly owner?: string | undefined;
  readonly op: NoteOp | RollCallOp | OneOffOp;
  /** Set once the server has refused this change for good. */
  readonly refusal?: { readonly status: number; readonly code: string; readonly message: string } | undefined;
}

export interface RunOutbox {
  readonly pending: readonly PendingOp[];
  readonly parked: readonly PendingOp[];
}

export interface FlushResult {
  readonly flushed: number;
  readonly remaining: number;
  readonly parked: number;
  readonly finished: boolean;
  readonly cancelled: boolean;
  /** Why sending stopped early; everything left stays queued. */
  readonly stoppedBy: MeetingApiError | null;
}

export const EMPTY_RUN_OUTBOX: RunOutbox = { pending: [], parked: [] };

// ── State and storage ────────────────────────────────────────────────────────

/** Entries that did not fit in browser storage, keyed by host-scoped storage key. */
const unstored = new Map<string, PendingOp>();
/** What the server confirmed, until a fetched run includes it. */
const confirmedNotes = new Map<string, RunNoteDto>();
const confirmedRollCalls = new Map<string, RunRollCallDto>();
const runOutboxes = new Map<string, RunOutbox>();
let runOutboxesHost: string | null = null;
const listeners = new Set<() => void>();
let oldQueueAdopted = false;

function entryPrefix(): string {
  const host = getDesktopHost();
  return host ? `${ENTRY_PREFIX}${host}:` : ENTRY_PREFIX;
}

function storageKey(opId: string): string {
  return `${entryPrefix()}${opId}`;
}

function changed(): void {
  runOutboxes.clear();
  for (const listener of [...listeners]) listener();
}

function onStorageEvent(event: StorageEvent): void {
  if (event.key === null || event.key.startsWith(entryPrefix())) changed();
}

export function subscribeOutboxState(listener: () => void): () => void {
  if (listeners.size === 0 && typeof window !== "undefined") {
    window.addEventListener("storage", onStorageEvent);
  }
  listeners.add(listener);
  return () => {
    listeners.delete(listener);
    if (listeners.size === 0 && typeof window !== "undefined") {
      window.removeEventListener("storage", onStorageEvent);
    }
  };
}

/** Calls back when another tab has sent or dropped one of this run's changes. */
export function subscribeSentElsewhere(runId: string, listener: () => void): () => void {
  const onEvent = (event: StorageEvent): void => {
    if (event.newValue === null && event.key?.startsWith(`${entryPrefix()}${runId}:`)) listener();
  };
  window.addEventListener("storage", onEvent);
  return () => {
    window.removeEventListener("storage", onEvent);
  };
}

export function getOutboxStorageWarning(): string | null {
  const prefix = entryPrefix();
  for (const key of unstored.keys()) {
    if (key.startsWith(prefix)) return STORAGE_WARNING_TEXT;
  }
  return null;
}

export function clearInMemoryOutboxState(): void {
  unstored.clear();
  confirmedNotes.clear();
  confirmedRollCalls.clear();
  oldQueueAdopted = false;
  changed();
}

function browserStorage(): Storage | null {
  if (typeof window === "undefined") return null;
  try {
    return window.localStorage;
  } catch {
    return null;
  }
}

function parseEntry(raw: string | null): PendingOp | null {
  if (raw === null) return null;
  try {
    const parsed: unknown = JSON.parse(raw);
    return typeof parsed === "object" && parsed !== null && "opId" in parsed && "op" in parsed
      ? (parsed as PendingOp)
      : null;
  } catch {
    return null;
  }
}

function store(entry: PendingOp): boolean {
  try {
    const storage = browserStorage();
    if (!storage) return false;
    storage.setItem(storageKey(entry.opId), JSON.stringify(entry));
    return true;
  } catch {
    return false;
  }
}

function write(entry: PendingOp): void {
  const key = storageKey(entry.opId);
  if (store(entry)) unstored.delete(key);
  else unstored.set(key, entry);
  changed();
}

function remove(opIds: readonly string[]): void {
  if (opIds.length === 0) return;
  const storage = browserStorage();
  for (const opId of opIds) {
    const key = storageKey(opId);
    unstored.delete(key);
    try {
      storage?.removeItem(key);
    } catch {
      // Blocked storage holds no entries.
    }
  }
  const prefix = entryPrefix();
  for (const [key, entry] of [...unstored.entries()]) {
    if (key.startsWith(prefix) && store(entry)) unstored.delete(key);
  }
  changed();
}

function readAll(): PendingOp[] {
  const prefix = entryPrefix();
  const byId = new Map<string, PendingOp>();
  const storage = browserStorage();
  if (storage) {
    try {
      if (getDesktopHost() === null) adoptOldQueue(storage);
      for (let index = 0; index < storage.length; index += 1) {
        const key = storage.key(index);
        if (!key?.startsWith(prefix)) continue;
        const entry = parseEntry(storage.getItem(key));
        if (entry) byId.set(entry.opId, entry);
      }
    } catch {
      // Blocked storage holds no entries.
    }
  }
  for (const [key, entry] of unstored.entries()) {
    if (key.startsWith(prefix)) byId.set(entry.opId, entry);
  }
  return [...byId.values()].sort((a, b) => a.order - b.order);
}

function read(opId: string): PendingOp | null {
  const key = storageKey(opId);
  const held = unstored.get(key);
  if (held) return held;
  try {
    return parseEntry(browserStorage()?.getItem(key) ?? null);
  } catch {
    return null;
  }
}

interface OldNotePayload {
  readonly path?: string;
  readonly kind: NoteKind;
  readonly body: string;
}

type OldOp =
  | OneOffOp
  | { readonly type: "note"; readonly noteId: string; readonly payload: OldNotePayload }
  | { readonly type: "rollCall"; readonly payload: { readonly data: RollCallData }; readonly baseData?: RollCallData };

interface OldEntry {
  readonly opId: string;
  readonly runId: string;
  readonly op: OldOp;
}

/** Moves changes left by the earlier list format into their own entries, once. */
function adoptOldQueue(storage: Storage): void {
  if (oldQueueAdopted) return;
  oldQueueAdopted = true;
  for (const key of OLD_QUEUE_KEYS) {
    const raw = storage.getItem(key);
    if (raw === null) continue;
    storage.removeItem(key);
    const parsed = JSON.parse(raw) as (OldEntry | { readonly op: OldEntry })[];
    for (const item of parsed) {
      const old = "opId" in item ? item : item.op;
      const entry = fromOldEntry(old);
      if (!store(entry)) unstored.set(storageKey(entry.opId), entry);
    }
  }
  storage.removeItem(OLD_DRAFTS_KEY);
}

function fromOldEntry({ opId, runId, op }: OldEntry): PendingOp {
  const order = nextOrder();
  if (op.type === "note") {
    const { path = null, kind, body } = op.payload;
    const edit = { base: { revision: 0, value: "" }, value: body };
    return { opId: noteOpId(runId, op.noteId), runId, order, op: { type: "note", noteId: op.noteId, path, kind, edit } };
  }
  if (op.type === "rollCall") {
    const { data } = op.payload;
    const edit = { base: { revision: 0, value: op.baseData ?? data }, value: data };
    return { opId: rollCallOpId(runId), runId, order, op: { type: "rollCall", edit } };
  }
  return { opId, runId, order, op };
}

// ── Reading the queue ────────────────────────────────────────────────────────

let lastOrder = 0;

function nextOrder(): number {
  lastOrder = Math.max(lastOrder + 1, Date.now() * 1000);
  return lastOrder;
}

function noteOpId(runId: string, noteId: string): string {
  return `${runId}:note:${noteId}`;
}

function rollCallOpId(runId: string): string {
  return `${runId}:roll-call`;
}

export function listPendingOps(runId?: string): PendingOp[] {
  return readAll().filter((entry) => !entry.refusal && (runId === undefined || entry.runId === runId));
}

export function listParkedOps(runId?: string): PendingOp[] {
  return readAll().filter((entry) => entry.refusal && (runId === undefined || entry.runId === runId));
}

/** One run's queue; the same object until the queue changes. */
export function getRunOutbox(runId: string): RunOutbox {
  const host = getDesktopHost();
  if (runOutboxesHost !== host) {
    runOutboxes.clear();
    runOutboxesHost = host;
  }
  const known = runOutboxes.get(runId);
  if (known) return known;
  const outbox = { pending: listPendingOps(runId), parked: listParkedOps(runId) };
  runOutboxes.set(runId, outbox);
  return outbox;
}

function latest<T extends { readonly revision: number }>(fetched: T | undefined, confirmed: T | undefined): T | undefined {
  return confirmed && confirmed.revision > (fetched?.revision ?? 0) ? confirmed : fetched;
}

/** The run's notes as this device should show them: saved text with unsent text on top. */
export function notesWithUnsent(runId: string, fetched: readonly RunNoteDto[], outbox: RunOutbox): RunNote[] {
  const notes = new Map<string, RunNote>();
  const saved = [
    ...fetched.map((note) => latest(note, confirmedNotes.get(noteOpId(runId, note.id))) ?? note),
    ...[...confirmedNotes.values()].filter((note) => note.runId === runId && !fetched.some((row) => row.id === note.id)),
  ];
  for (const note of saved) notes.set(note.id, { ...note, path: note.path ?? null });
  for (const { op } of [...outbox.pending, ...outbox.parked]) {
    if (op.type !== "note") continue;
    const known = notes.get(op.noteId);
    notes.set(op.noteId, {
      ...known,
      id: op.noteId,
      runId,
      path: op.path,
      kind: op.kind,
      body: op.edit.value,
      revision: op.edit.base.revision,
      updatedAt: known?.updatedAt ?? "",
    });
  }
  return [...notes.values()];
}

/** The roll call as this device should show it, or null when neither side has one. */
export function rollCallWithUnsent(runId: string, fetched: RunRollCallDto | undefined, outbox: RunOutbox): RollCallData | null {
  for (const { op } of [...outbox.pending, ...outbox.parked]) {
    if (op.type === "rollCall") return op.edit.value;
  }
  return latest(fetched, confirmedRollCalls.get(runId))?.data ?? null;
}

// ── Queueing changes ─────────────────────────────────────────────────────────

function fingerprint(value: unknown): number {
  return hashStr(JSON.stringify(value));
}

/** Records that `edit` is about to be sent, in case the answer never comes. */
function asSent<T>(edit: UnsentEdit<T>): UnsentEdit<T> {
  return { ...edit, sent: [...new Set([...(edit.sent ?? []), fingerprint(edit.value)])] };
}

function same<T>(a: T, b: T): boolean {
  return a === b || JSON.stringify(a) === JSON.stringify(b);
}

/** Adds an edit made on `shown` to the unsent one, which another tab may have changed meanwhile. */
function extendEdit<T>(existing: UnsentEdit<T> | undefined, shown: T, next: T, saved: SavedValue<T>, merge: Merge<T>): UnsentEdit<T> {
  if (!existing) return { base: saved, value: next };
  return { ...existing, value: same(existing.value, shown) ? next : merge(shown, next, existing.value) };
}

export interface NoteChange {
  readonly runId: string;
  readonly noteId: string;
  readonly path: string | null;
  readonly kind: NoteKind;
  /** The text on screen before this change. */
  readonly shown: string;
  readonly body: string;
  /** The note in the run as last fetched. */
  readonly fetched?: RunNoteDto | undefined;
  readonly owner?: string | undefined;
}

export function queueNote({ runId, noteId, path, kind, shown, body, fetched, owner }: NoteChange): void {
  const opId = noteOpId(runId, noteId);
  const existing = read(opId);
  const saved = latest(fetched, confirmedNotes.get(opId));
  const edit = extendEdit(
    existing?.op.type === "note" ? existing.op.edit : undefined,
    shown,
    body,
    { revision: saved?.revision ?? 0, value: saved?.body ?? "" },
    mergeNote,
  );
  write({
    opId,
    runId,
    order: existing?.order ?? nextOrder(),
    ...(owner !== undefined ? { owner } : existing?.owner !== undefined ? { owner: existing.owner } : {}),
    op: { type: "note", noteId, path, kind, edit },
  });
}

export function queueRollCall(
  runId: string,
  shown: RollCallData,
  next: RollCallData,
  fetched: RunRollCallDto | undefined,
  owner?: string,
): void {
  const opId = rollCallOpId(runId);
  const existing = read(opId);
  const saved = latest(fetched, confirmedRollCalls.get(runId));
  const edit = extendEdit(
    existing?.op.type === "rollCall" ? existing.op.edit : undefined,
    shown,
    next,
    { revision: saved?.revision ?? 0, value: saved?.data ?? shown },
    mergeRollCall,
  );
  write({
    opId,
    runId,
    order: existing?.order ?? nextOrder(),
    ...(owner !== undefined ? { owner } : existing?.owner !== undefined ? { owner: existing.owner } : {}),
    op: { type: "rollCall", edit },
  });
}

export function queueOp(runId: string, op: OneOffOp, owner?: string): void {
  const order = nextOrder();
  const once = op.type === "finish" || op.type === "cancel";
  write({
    opId: `${runId}:${op.type}${once ? "" : `:${order}:${Math.random().toString(36).slice(2)}`}`,
    runId,
    order,
    ...(owner !== undefined ? { owner } : {}),
    op,
  });
}

export function removePendingOp(opId: string): void {
  remove([opId]);
}

export function dismissParkedOp(opId: string): void {
  remove([opId]);
}

export function retryParkedOp(opId: string): void {
  const entry = read(opId);
  if (entry) write({ ...entry, refusal: undefined });
}

/** Drops everything queued for a run that no longer exists. */
export function forgetRun(runId: string): void {
  remove(readAll().filter((entry) => entry.runId === runId).map((entry) => entry.opId));
}

// ── Following the server ─────────────────────────────────────────────────────

/** Moves an unsent edit onto the server's value, or returns null when nothing is left to send. */
function rebase<T>(edit: UnsentEdit<T>, saved: SavedValue<T>, merge: Merge<T>, acknowledged?: T): UnsentEdit<T> | null {
  if (acknowledged !== undefined && same(edit.value, acknowledged)) return null;
  if (saved.revision < edit.base.revision) return edit;
  if (saved.revision === edit.base.revision && acknowledged === undefined) {
    return same(edit.value, saved.value) ? null : edit;
  }
  // The server holding exactly what was sent means that save arrived and only its answer was lost.
  const base = acknowledged ?? (edit.sent?.includes(fingerprint(saved.value)) ? saved.value : edit.base.value);
  const value = merge(base, edit.value, saved.value);
  return same(value, saved.value) ? null : { base: saved, value };
}

function keepOrRemove(entry: PendingOp, op: NoteOp | RollCallOp | null): void {
  if (op === null) remove([entry.opId]);
  else if (!same(op, entry.op)) write({ ...entry, op });
}

function followNote(opId: string, note: RunNoteDto, acknowledged?: string): void {
  const entry = read(opId);
  if (entry?.op.type !== "note") return;
  const edit = rebase(entry.op.edit, { revision: note.revision, value: note.body }, mergeNote, acknowledged);
  keepOrRemove(entry, edit && { ...entry.op, edit });
}

function followRollCall(runId: string, rollCall: RunRollCallDto, acknowledged?: RollCallData): void {
  const entry = read(rollCallOpId(runId));
  if (entry?.op.type !== "rollCall") return;
  const edit = rebase(entry.op.edit, { revision: rollCall.revision, value: rollCall.data }, mergeRollCall, acknowledged);
  keepOrRemove(entry, edit && { ...entry.op, edit });
}

/** Brings unsent notes and roll call up to date with a freshly fetched run. */
export function followSnapshot(runId: string, snapshot: RunSnapshotDto): void {
  for (const note of snapshot.notes) {
    const opId = noteOpId(runId, note.id);
    if ((confirmedNotes.get(opId)?.revision ?? Infinity) <= note.revision) confirmedNotes.delete(opId);
    followNote(opId, note);
  }
  if (snapshot.rollCall) {
    if ((confirmedRollCalls.get(runId)?.revision ?? Infinity) <= snapshot.rollCall.revision) confirmedRollCalls.delete(runId);
    followRollCall(runId, snapshot.rollCall);
  }
}

// ── Sending ──────────────────────────────────────────────────────────────────

async function deliverNote(client: MeetingHudApiClient, entry: PendingOp, op: NoteOp): Promise<void> {
  const { base, value } = op.edit;
  write({ ...entry, op: { ...op, edit: asSent(op.edit) } });
  const { note } = await client.upsertNote(entry.runId, op.noteId, {
    path: op.path ?? undefined,
    kind: op.kind,
    body: value,
    baseRevision: base.revision,
  });
  confirmedNotes.set(entry.opId, note);
  followNote(entry.opId, note, value);
}

async function deliverRollCall(client: MeetingHudApiClient, entry: PendingOp, op: RollCallOp): Promise<void> {
  const { base, value } = op.edit;
  write({ ...entry, op: { ...op, edit: asSent(op.edit) } });
  const { rollCall } = await client.upsertRollCall(entry.runId, { data: value, baseRevision: base.revision });
  confirmedRollCalls.set(entry.runId, rollCall);
  followRollCall(entry.runId, rollCall, value);
}

async function deliver(client: MeetingHudApiClient, entry: PendingOp): Promise<void> {
  const { op, runId, opId } = entry;
  switch (op.type) {
    case "note":
      await deliverNote(client, entry, op);
      return;
    case "rollCall":
      await deliverRollCall(client, entry, op);
      return;
    case "events":
      await client.appendEvents(runId, op.events);
      break;
    case "ratings":
      await client.updateRatings(runId, op.ratings);
      break;
    case "finish":
      await client.finishRun(runId, op.payload);
      break;
    case "cancel":
      await client.deleteRun(runId).catch((error: unknown) => {
        if (!(error instanceof MeetingApiError && error.isNotFound)) throw error;
      });
      forgetRun(runId);
      return;
  }
  remove([opId]);
}

/** Moves the entry onto the saved value a 409 carried. Returns false when there was none. */
function followConflict(entry: PendingOp, error: MeetingApiError): boolean {
  const { note, rollCall } = error.conflictData ?? {};
  if (entry.op.type === "note" && note) {
    confirmedNotes.set(entry.opId, note);
    followNote(entry.opId, note);
    return true;
  }
  if (entry.op.type === "rollCall" && rollCall) {
    confirmedRollCalls.set(entry.runId, rollCall);
    followRollCall(entry.runId, rollCall);
    return true;
  }
  return false;
}

type SendOutcome = "sent" | "parked" | MeetingApiError;

async function send(client: MeetingHudApiClient, opId: string): Promise<SendOutcome> {
  for (let round = 1; ; round += 1) {
    const entry = read(opId);
    if (!entry) return "sent";
    try {
      await deliver(client, entry);
      return "sent";
    } catch (error) {
      if (!(error instanceof MeetingApiError)) throw error;
      if (followConflict(entry, error)) {
        if (round < MAX_CONFLICT_ROUNDS) continue;
        return error;
      }
      if (!error.isPermanentRefusal) return error;
      const { status, code, message } = error;
      write({ ...(read(opId) ?? entry), refusal: { status, code, message } });
      return "parked";
    }
  }
}

const sendingInThisTab = new Map<string, Promise<unknown>>();

/** One sender per run across all tabs, so no change is sent twice. */
function whileOnlySender<T>(runId: string, work: () => Promise<T>): Promise<T> {
  const locks = typeof navigator === "undefined" ? undefined : (navigator as { locks?: LockManager }).locks;
  if (locks) return locks.request(`${LOCK_PREFIX}${runId}`, work);
  const turn = (sendingInThisTab.get(runId) ?? Promise.resolve()).then(work);
  sendingInThisTab.set(runId, turn.catch(() => undefined));
  return turn;
}

/**
 * Sends a run's queued changes in order. An outage, a sign-in problem or a server fault stops here and
 * keeps the rest queued; only a change the server refuses for good is parked.
 */
export function flushPendingOps(client: MeetingHudApiClient, runId: string): Promise<FlushResult> {
  return whileOnlySender(runId, async () => {
    const queue = listPendingOps(runId).filter((entry) => client.canSend(entry));
    const cancel = queue.filter((entry) => entry.op.type === "cancel");
    const result = { flushed: 0, parked: 0, finished: false, cancelled: false };
    let stoppedBy: MeetingApiError | null = null;
    for (const { opId, op } of cancel.length > 0 ? cancel : queue) {
      const outcome = await send(client, opId);
      if (outcome instanceof MeetingApiError) {
        stoppedBy = outcome;
        break;
      }
      if (outcome === "parked") {
        result.parked += 1;
        continue;
      }
      result.flushed += 1;
      result.finished ||= op.type === "finish";
      result.cancelled ||= op.type === "cancel";
    }
    return {
      ...result,
      remaining: listPendingOps(runId).filter((entry) => client.canSend(entry)).length,
      stoppedBy,
    };
  });
}
