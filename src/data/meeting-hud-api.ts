/**
 * Typed HTTP API client, browser device-storage helpers (SSR-safe), offline
 * draft/op queue, and TanStack Query hooks for the Done When Meeting HUD API.
 *
 * DTO shapes mirror `server/internal/model/model.go` and `server/internal/api/dto.go`.
 */

import {
  useMutation,
  useQuery,
  useQueryClient,
  type UseMutationResult,
  type UseQueryResult,
} from "@tanstack/react-query";
import {
  createTauriFetch,
  isTauriDesktop,
} from "../components/desktop/desktop-bridge";
import type {
  FinishSummary,
  NoteKind,
  RollCallData,
  TimingEventType,
} from "../lib/meeting-hud-core";

// ── Constants ─────────────────────────────────────────────────────────────────

export const OWNER_TOKEN_HEADER = "X-DoneWhen-Owner-Token";
export const OWNER_TOKEN_STORAGE_KEY = "done-when:owner-token";
const NOTE_DRAFTS_STORAGE_KEY = "done-when:meeting-note-drafts";
const PENDING_OPS_STORAGE_KEY = "done-when:meeting-pending-ops";
const PARKED_OPS_STORAGE_KEY = "done-when:meeting-parked-ops";
export const DEFAULT_SHARED_POLL_MS = 2000;

// ── Server DTOs (mirroring model.go & dto.go) ────────────────────────────────

export type OwnerKind = "account" | "link";

export interface ErrorResponseDto {
  readonly error: string;
  readonly message: string;
}

export interface MeetingTypeDto {
  readonly id: string;
  readonly title: string;
  readonly yamlContent: string;
  readonly contentHash: string;
  readonly version: number;
  readonly createdAt: string;
  readonly updatedAt: string;
  readonly deletedAt?: string;
}

export interface MeetingTypeSummaryDto {
  readonly id: string;
  readonly title: string;
  readonly contentHash: string;
  readonly version: number;
  readonly createdAt: string;
  readonly updatedAt: string;
}

export interface MeetingRunDto {
  readonly id: string;
  readonly templateId: string;
  readonly templateHash: string;
  readonly resolvedTemplateYaml: string;
  readonly startedAt: string;
  readonly durationMinutes: number;
  readonly activePath?: string;
  readonly completedAt?: string;
  readonly changeSeq: number;
  readonly finishSummary?: FinishSummary;
  readonly createdAt: string;
  readonly updatedAt: string;
}

export interface TimingEventDto {
  readonly id: string;
  readonly runId: string;
  readonly seq: number;
  readonly path: string;
  readonly eventType: TimingEventType;
  readonly timestamp: string;
  readonly createdAt: string;
}

export interface RunNoteDto {
  readonly id: string;
  readonly runId: string;
  readonly path?: string;
  readonly kind: NoteKind;
  readonly body: string;
  readonly revision: number;
  readonly createdAt: string;
  readonly updatedAt: string;
}

export interface RunRollCallDto {
  readonly runId: string;
  readonly data: RollCallData;
  readonly revision: number;
  readonly updatedAt: string;
}

export interface RunRatingDto {
  readonly runId: string;
  readonly path: string;
  readonly participant: string;
  readonly score: number;
  readonly updatedAt: string;
}

export interface RatingUpdateDto {
  readonly path: string;
  readonly participant: string;
  readonly score: number | null;
}

export interface RunSnapshotDto {
  readonly run: MeetingRunDto;
  readonly events: readonly TimingEventDto[];
  readonly notes: readonly RunNoteDto[];
  readonly rollCall?: RunRollCallDto;
  readonly ratings: readonly RunRatingDto[];
  readonly serverTime: string;
}

export interface RunSummaryDto {
  readonly id: string;
  readonly templateId: string;
  readonly templateHash: string;
  readonly startedAt: string;
  readonly durationMinutes: number;
  readonly completedAt?: string;
  readonly changeSeq: number;
  readonly finishSummary?: FinishSummary;
}

export interface LibraryTypeSummaryDto {
  readonly id: string;
  readonly title: string;
  readonly version: number;
  readonly contentHash: string;
  readonly deleted: boolean;
  readonly runCount: number;
  readonly unfinishedCount: number;
  readonly completedCount: number;
  readonly averageActualDurationSeconds?: number;
  readonly averageSectionElapsedSeconds: Readonly<Record<string, number>>;
}

export interface LibraryViewDto {
  readonly latestRunId?: string;
  readonly current?: RunSummaryDto;
  readonly unfinished: readonly RunSummaryDto[];
  readonly completed: readonly RunSummaryDto[];
  readonly types: readonly LibraryTypeSummaryDto[];
  readonly serverTime: string;
}

export interface ClaimResultDto {
  readonly movedTypes: number;
  readonly skippedConflictTypes: number;
  readonly movedRuns: number;
  readonly updatedSessionState: boolean;
}

export interface OwnerLinkResponseDto {
  readonly ownerToken: string;
  readonly serverTime: string;
}

export interface ClaimOwnerLinkResponseDto {
  readonly result: ClaimResultDto;
  readonly serverTime: string;
}

export interface MeetingTypeListResponseDto {
  readonly types: readonly MeetingTypeSummaryDto[];
  readonly serverTime: string;
}

export interface MeetingTypeResponseDto {
  readonly type: MeetingTypeDto;
  readonly serverTime: string;
}

export interface SaveMeetingTypeRequestDto {
  readonly title: string;
  readonly yamlContent: string;
  readonly expectedUpdatedAt?: string | undefined;
}

export interface ImportMeetingTypeItemDto {
  readonly id: string;
  readonly title: string;
  readonly yamlContent: string;
}

export interface ImportMeetingTypesRequestDto {
  readonly items: readonly ImportMeetingTypeItemDto[];
}

export interface ImportMeetingTypesResponseDto {
  readonly types: readonly MeetingTypeDto[];
  readonly serverTime: string;
}

export interface CreateRunRequestDto {
  readonly id: string;
  readonly templateId: string;
  readonly templateHash: string;
  readonly resolvedTemplateYaml: string;
  readonly startedAt: string;
  readonly durationMinutes: number;
  readonly initialEventId: string;
  readonly initialPath: string;
  readonly initialTimestamp?: string;
}

export interface CreateRunResponseDto {
  readonly run: MeetingRunDto;
  readonly events: readonly TimingEventDto[];
  readonly serverTime: string;
}

export interface UpdateBoundsRequestDto {
  readonly startedAt: string;
  readonly durationMinutes: number;
}

export interface RunResponseDto {
  readonly run: MeetingRunDto;
  readonly serverTime: string;
}

export interface AppendEventItemDto {
  readonly id: string;
  readonly path: string;
  readonly eventType: TimingEventType;
  readonly timestamp: string;
}

export interface AppendEventsRequestDto {
  readonly events: readonly AppendEventItemDto[];
}

export interface AppendEventsResponseDto {
  readonly events: readonly TimingEventDto[];
  readonly changeSeq: number;
  readonly serverTime: string;
}

export interface UpsertNoteRequestDto {
  readonly path?: string | undefined;
  readonly kind: NoteKind;
  readonly body: string;
  readonly revision: number;
}

export interface NoteResponseDto {
  readonly note: RunNoteDto;
  readonly changeSeq: number;
  readonly serverTime: string;
}

export interface UpsertRollCallRequestDto {
  readonly data: RollCallData;
  readonly revision: number;
}

export interface RollCallResponseDto {
  readonly rollCall: RunRollCallDto;
  readonly changeSeq: number;
  readonly serverTime: string;
}

export interface UpdateRatingsRequestDto {
  readonly ratings: readonly RatingUpdateDto[];
}

export interface RatingsResponseDto {
  readonly ratings: readonly RunRatingDto[];
  readonly changeSeq: number;
  readonly serverTime: string;
}

export interface FinishRunRequestDto {
  readonly completedAt?: string | undefined;
  readonly summary: FinishSummary;
}

export interface FinishRunResponseDto {
  readonly run: MeetingRunDto;
  readonly didComplete: boolean;
  readonly serverTime: string;
}

export interface ShareLinkResponseDto {
  readonly runId: string;
  readonly shareToken: string;
  readonly serverTime: string;
}

export interface RealtimeGrantResponseDto {
  readonly channel: string;
  readonly token: string;
  readonly expiresAt: string;
  readonly serverTime: string;
}

// ── Errors ───────────────────────────────────────────────────────────────────

export interface MeetingApiConflictData {
  readonly note?: RunNoteDto | undefined;
  readonly rollCall?: RunRollCallDto | undefined;
  readonly type?: MeetingTypeDto | undefined;
}

export class MeetingApiError extends Error {
  readonly status: number;
  readonly code: string;
  readonly conflictData?: MeetingApiConflictData | undefined;

  constructor(
    status: number,
    code: string,
    message: string,
    conflictData?: MeetingApiConflictData,
  ) {
    super(message);
    this.name = "MeetingApiError";
    this.status = status;
    this.code = code;
    this.conflictData = conflictData;
  }

  get isRunFinished(): boolean {
    return this.status === 409 && this.code === "run_finished";
  }

  get isConflict(): boolean {
    return this.status === 409;
  }

  get isNotFound(): boolean {
    return this.status === 404;
  }

  get isUnauthorized(): boolean {
    return this.status === 401;
  }

  get isNetwork(): boolean {
    return this.status === 0 && this.code === "network_error";
  }

  get isTransient(): boolean {
    return this.isNetwork || this.status === 429 || this.status >= 500;
  }

  get isPermanentRefusal(): boolean {
    return (
      this.status >= 400 &&
      this.status < 500 &&
      this.status !== 401 &&
      this.status !== 429 &&
      (!this.isConflict || this.isRunFinished)
    );
  }
}

// ── HTTP Client ──────────────────────────────────────────────────────────────

export type BearerTokenProvider = (options?: {
  readonly forceRefresh?: boolean;
}) => Promise<string | undefined>;

export interface MeetingHudApiClientOptions {
  readonly baseUrl?: string | undefined;
  readonly bearerToken?: string | undefined;
  readonly bearerTokenProvider?: BearerTokenProvider | undefined;
  readonly ownerToken?: string | undefined;
  readonly fetchImpl?: typeof fetch | undefined;
}

interface RequestOptions {
  readonly method?: string;
  readonly body?: unknown;
  readonly headers?: Readonly<Record<string, string>>;
  readonly omitAuth?: boolean;
  readonly expectText?: boolean;
  readonly expectNoContent?: boolean;
}

function hasServerTime(value: unknown): value is { serverTime: string } {
  return (
    typeof value === "object" &&
    value !== null &&
    "serverTime" in value &&
    typeof (value as { serverTime?: unknown }).serverTime === "string"
  );
}

function isErrorEnvelope(value: unknown): value is ErrorResponseDto {
  return (
    typeof value === "object" &&
    value !== null &&
    "error" in value &&
    typeof (value as { error?: unknown }).error === "string" &&
    "message" in value &&
    typeof (value as { message?: unknown }).message === "string"
  );
}

function extractConflictData(value: unknown): MeetingApiConflictData | undefined {
  if (typeof value !== "object" || value === null) return undefined;
  const record = value as Record<string, unknown>;
  const note =
    typeof record["note"] === "object" && record["note"] !== null
      ? (record["note"] as RunNoteDto)
      : undefined;
  const rollCall =
    typeof record["rollCall"] === "object" && record["rollCall"] !== null
      ? (record["rollCall"] as RunRollCallDto)
      : undefined;
  const type =
    typeof record["type"] === "object" && record["type"] !== null
      ? (record["type"] as MeetingTypeDto)
      : undefined;
  if (!note && !rollCall && !type) return undefined;
  return { note, rollCall, type };
}

export class MeetingHudApiClient {
  private readonly baseUrl: string;
  private readonly bearerToken: string | undefined;
  private readonly bearerTokenProvider: BearerTokenProvider | undefined;
  private ownerToken: string | undefined;
  private readonly fetchImpl: typeof fetch;
  private serverTimeOffsetMs = 0;

  constructor(options: MeetingHudApiClientOptions = {}) {
    this.baseUrl = (options.baseUrl ?? "").replace(/\/+$/, "");
    this.bearerToken = options.bearerToken;
    this.bearerTokenProvider = options.bearerTokenProvider;
    this.ownerToken = options.ownerToken;
    this.fetchImpl = options.fetchImpl ?? globalThis.fetch.bind(globalThis);
  }

  hasBearerAuth(): boolean {
    return Boolean(this.bearerToken || this.bearerTokenProvider);
  }

  getServerTimeOffsetMs(): number {
    return this.serverTimeOffsetMs;
  }

  setOwnerToken(token: string | undefined): void {
    this.ownerToken = token;
  }

  getOwnerToken(): string | undefined {
    return this.ownerToken;
  }

  serverNow(): Date {
    return new Date(Date.now() + this.serverTimeOffsetMs);
  }

  private recordServerTime(payload: unknown): void {
    if (!hasServerTime(payload)) return;
    const serverMs = Date.parse(payload.serverTime);
    if (!Number.isNaN(serverMs)) {
      this.serverTimeOffsetMs = serverMs - Date.now();
    }
  }

  private async resolveBearerToken(forceRefresh = false): Promise<string | undefined> {
    if (this.bearerTokenProvider) {
      const fresh = await this.bearerTokenProvider(
        forceRefresh ? { forceRefresh: true } : undefined,
      );
      if (fresh && fresh.trim().length > 0) return fresh.trim();
    }
    return this.bearerToken;
  }

  async refreshBearerToken(): Promise<string | undefined> {
    return this.resolveBearerToken(true);
  }

  private async buildHeaders(
    options: RequestOptions,
    overrideBearer?: string,
  ): Promise<{ headers: Headers; usedAuth: "bearer" | "owner" | "none" }> {
    const headers = new Headers();
    let usedAuth: "bearer" | "owner" | "none" = "none";
    if (options.body !== undefined) {
      headers.set("Content-Type", "application/json");
    }
    if (!options.omitAuth) {
      const bearer = overrideBearer ?? (await this.resolveBearerToken(false));
      if (bearer) {
        headers.set("Authorization", `Bearer ${bearer}`);
        usedAuth = "bearer";
      } else if (this.ownerToken) {
        headers.set(OWNER_TOKEN_HEADER, this.ownerToken);
        usedAuth = "owner";
      }
    }
    if (options.headers) {
      for (const [key, value] of Object.entries(options.headers)) {
        headers.set(key, value);
      }
    }
    return { headers, usedAuth };
  }

  private async performFetch(
    url: string,
    options: RequestOptions,
    overrideBearer?: string,
  ): Promise<{ response: Response; usedAuth: "bearer" | "owner" | "none" }> {
    const { headers, usedAuth } = await this.buildHeaders(options, overrideBearer);
    const init: RequestInit = {
      method: options.method ?? "GET",
      headers,
    };
    if (options.body !== undefined) {
      init.body = JSON.stringify(options.body);
    }

    let response: Response;
    try {
      response = await this.fetchImpl(url, init);
    } catch (err) {
      const detail = err instanceof Error ? err.message : "Network request failed";
      throw new MeetingApiError(0, "network_error", detail);
    }
    return { response, usedAuth };
  }

  private async request<T>(path: string, options: RequestOptions = {}): Promise<T> {
    const url = `${this.baseUrl}${path}`;
    const firstAttempt = await this.performFetch(url, options);
    let response = firstAttempt.response;
    const { usedAuth } = firstAttempt;

    // F70 & F97: On 401 when signed in (either old anonymous owner token revoked during claim,
    // or expired Bearer token), renew/obtain Bearer token and retry once automatically.
    if (!options.omitAuth && response.status === 401 && this.hasBearerAuth()) {
      const retryBearer =
        usedAuth === "owner" || usedAuth === "none"
          ? ((await this.resolveBearerToken(false)) ?? (await this.resolveBearerToken(true)))
          : this.bearerTokenProvider
            ? await this.resolveBearerToken(true)
            : undefined;
      if (retryBearer) {
        if (usedAuth === "owner") {
          this.ownerToken = undefined;
        }
        ({ response } = await this.performFetch(url, options, retryBearer));
      }
    }

    if (!response.ok) {
      let code = "http_error";
      let message = `${response.status} ${response.statusText}`.trim();
      let conflictData: MeetingApiConflictData | undefined;
      try {
        const errBody: unknown = await response.json();
        if (isErrorEnvelope(errBody)) {
          code = errBody.error;
          message = errBody.message;
        }
        conflictData = extractConflictData(errBody);
      } catch {
        // Keep HTTP fallback code/message.
      }
      throw new MeetingApiError(response.status, code, message, conflictData);
    }

    if (options.expectNoContent || response.status === 204) {
      return undefined as T;
    }

    if (options.expectText) {
      return (await response.text()) as T;
    }

    const data: unknown = await response.json();
    this.recordServerTime(data);
    return data as T;
  }

  async mintOwnerLink(): Promise<OwnerLinkResponseDto> {
    return this.request<OwnerLinkResponseDto>("/api/v1/owner-links", {
      method: "POST",
      omitAuth: true,
    });
  }

  async claimOwnerLink(ownerToken: string): Promise<ClaimOwnerLinkResponseDto> {
    const headers: Record<string, string> = {
      [OWNER_TOKEN_HEADER]: ownerToken,
    };
    const bearer = await this.resolveBearerToken();
    if (bearer) {
      headers["Authorization"] = `Bearer ${bearer}`;
    }
    return this.request<ClaimOwnerLinkResponseDto>(
      "/api/v1/owner-links/claim",
      {
        method: "POST",
        headers,
        omitAuth: true,
      },
    );
  }

  async getLibrary(): Promise<LibraryViewDto> {
    return this.request<LibraryViewDto>("/api/v1/library");
  }

  async listMeetingTypes(): Promise<MeetingTypeListResponseDto> {
    return this.request<MeetingTypeListResponseDto>("/api/v1/meeting-types");
  }

  async getMeetingType(id: string): Promise<MeetingTypeResponseDto> {
    return this.request<MeetingTypeResponseDto>(
      `/api/v1/meeting-types/${encodeURIComponent(id)}`,
    );
  }

  async saveMeetingType(
    id: string,
    payload: SaveMeetingTypeRequestDto,
  ): Promise<MeetingTypeResponseDto> {
    return this.request<MeetingTypeResponseDto>(
      `/api/v1/meeting-types/${encodeURIComponent(id)}`,
      { method: "PUT", body: payload },
    );
  }

  async deleteMeetingType(id: string): Promise<void> {
    await this.request<undefined>(
      `/api/v1/meeting-types/${encodeURIComponent(id)}`,
      { method: "DELETE", expectNoContent: true },
    );
  }

  async importMeetingTypes(
    payload: ImportMeetingTypesRequestDto,
  ): Promise<ImportMeetingTypesResponseDto> {
    return this.request<ImportMeetingTypesResponseDto>(
      "/api/v1/meeting-types/import",
      { method: "POST", body: payload },
    );
  }

  async exportMeetingType(id: string): Promise<string> {
    return this.request<string>(
      `/api/v1/meeting-types/${encodeURIComponent(id)}/export`,
      { expectText: true },
    );
  }

  async createRun(payload: CreateRunRequestDto): Promise<CreateRunResponseDto> {
    return this.request<CreateRunResponseDto>("/api/v1/meeting-runs", {
      method: "POST",
      body: payload,
    });
  }

  async getRun(id: string, sinceSeq?: number): Promise<RunSnapshotDto> {
    const query =
      sinceSeq !== undefined && sinceSeq > 0 ? `?sinceSeq=${sinceSeq}` : "";
    return this.request<RunSnapshotDto>(
      `/api/v1/meeting-runs/${encodeURIComponent(id)}${query}`,
    );
  }

  async updateBounds(
    id: string,
    payload: UpdateBoundsRequestDto,
  ): Promise<RunResponseDto> {
    return this.request<RunResponseDto>(
      `/api/v1/meeting-runs/${encodeURIComponent(id)}/bounds`,
      { method: "PATCH", body: payload },
    );
  }

  async appendEvents(
    id: string,
    events: readonly AppendEventItemDto[],
  ): Promise<AppendEventsResponseDto> {
    const body: AppendEventsRequestDto = { events };
    return this.request<AppendEventsResponseDto>(
      `/api/v1/meeting-runs/${encodeURIComponent(id)}/events`,
      { method: "POST", body },
    );
  }

  async upsertNote(
    runId: string,
    noteId: string,
    payload: UpsertNoteRequestDto,
  ): Promise<NoteResponseDto> {
    return this.request<NoteResponseDto>(
      `/api/v1/meeting-runs/${encodeURIComponent(runId)}/notes/${encodeURIComponent(noteId)}`,
      { method: "PUT", body: payload },
    );
  }

  async upsertRollCall(
    runId: string,
    payload: UpsertRollCallRequestDto,
  ): Promise<RollCallResponseDto> {
    return this.request<RollCallResponseDto>(
      `/api/v1/meeting-runs/${encodeURIComponent(runId)}/roll-call`,
      { method: "PUT", body: payload },
    );
  }

  async updateRatings(
    runId: string,
    ratings: readonly RatingUpdateDto[],
  ): Promise<RatingsResponseDto> {
    const body: UpdateRatingsRequestDto = { ratings };
    return this.request<RatingsResponseDto>(
      `/api/v1/meeting-runs/${encodeURIComponent(runId)}/ratings`,
      { method: "PUT", body },
    );
  }

  async finishRun(
    runId: string,
    payload: FinishRunRequestDto,
  ): Promise<FinishRunResponseDto> {
    return this.request<FinishRunResponseDto>(
      `/api/v1/meeting-runs/${encodeURIComponent(runId)}/finish`,
      { method: "POST", body: payload },
    );
  }

  async createShareLink(runId: string): Promise<ShareLinkResponseDto> {
    return this.request<ShareLinkResponseDto>(
      `/api/v1/meeting-runs/${encodeURIComponent(runId)}/share-link`,
      { method: "POST" },
    );
  }

  async rotateShareLink(runId: string): Promise<ShareLinkResponseDto> {
    return this.request<ShareLinkResponseDto>(
      `/api/v1/meeting-runs/${encodeURIComponent(runId)}/share-link/rotate`,
      { method: "POST" },
    );
  }

  async createRunRealtimeGrant(runId: string): Promise<RealtimeGrantResponseDto> {
    return this.request<RealtimeGrantResponseDto>(
      `/api/v1/meeting-runs/${encodeURIComponent(runId)}/realtime-grant`,
      { method: "POST" },
    );
  }

  async createSharedRunRealtimeGrant(
    shareToken: string,
  ): Promise<RealtimeGrantResponseDto> {
    return this.request<RealtimeGrantResponseDto>(
      `/api/v1/share/${encodeURIComponent(shareToken)}/realtime-grant`,
      { method: "POST", omitAuth: true },
    );
  }

  async deleteRun(runId: string): Promise<void> {
    await this.request<undefined>(
      `/api/v1/meeting-runs/${encodeURIComponent(runId)}`,
      { method: "DELETE", expectNoContent: true },
    );
  }

  async getSharedRun(token: string, sinceSeq?: number): Promise<RunSnapshotDto> {
    const query =
      sinceSeq !== undefined && sinceSeq > 0 ? `?sinceSeq=${sinceSeq}` : "";
    return this.request<RunSnapshotDto>(
      `/api/v1/share/${encodeURIComponent(token)}${query}`,
      { omitAuth: true },
    );
  }
}

// ── Collision-Free Note ID Encoding (F104) ───────────────────────────────────

function encodeUtf8Base64Url(input: string): string {
  const bytes = new TextEncoder().encode(input);
  let binary = "";
  for (const byte of bytes) {
    binary += String.fromCharCode(byte);
  }
  return btoa(binary)
    .replaceAll("+", "-")
    .replaceAll("/", "_")
    .replaceAll("=", "");
}

/**
 * Deterministic, collision-free, URL-path-safe note ID for an agenda item path.
 * Ensures distinct paths like `q1/sales-review` and `q1-sales/review` never collide.
 */
export function noteIdForPath(path: string): string {
  return `note-${encodeUtf8Base64Url(path)}`;
}

// ── SSR-Safe Browser Storage Helpers with In-Memory Fallback (F102) ──────────

const STORAGE_WARNING_TEXT =
  "Browser storage is full or blocked. Unsaved changes are kept in memory until synced — keep this tab open.";

let memoryNoteDrafts: Record<string, NoteDraft> = {};
let memoryPendingOps: PendingOp[] = [];
let memoryParkedOps: ParkedOp[] = [];
let storageDegraded = false;
let storageWarning: string | null = null;
const outboxListeners = new Set<() => void>();

function notifyOutboxListeners(): void {
  for (const listener of [...outboxListeners]) {
    listener();
  }
}

export function subscribeOutboxState(listener: () => void): () => void {
  outboxListeners.add(listener);
  if (typeof window !== "undefined") {
    window.addEventListener("storage", listener);
  }
  return () => {
    outboxListeners.delete(listener);
    if (typeof window !== "undefined") {
      window.removeEventListener("storage", listener);
    }
  };
}

export function getOutboxStorageWarning(): string | null {
  return storageWarning;
}

export function clearInMemoryOutboxState(): void {
  memoryNoteDrafts = {};
  memoryPendingOps = [];
  memoryParkedOps = [];
  storageDegraded = false;
  storageWarning = null;
  notifyOutboxListeners();
}

function getStorage(): Storage | null {
  if (typeof window === "undefined") return null;
  try {
    return window.localStorage;
  } catch {
    storageDegraded = true;
    storageWarning = STORAGE_WARNING_TEXT;
    return null;
  }
}

function readJsonRecord<T>(key: string, memoryFallback: Record<string, T>): Record<string, T> {
  if (storageDegraded) return { ...memoryFallback };
  const storage = getStorage();
  if (!storage) return { ...memoryFallback };
  try {
    const raw = storage.getItem(key);
    if (!raw) return {};
    const parsed: unknown = JSON.parse(raw);
    if (typeof parsed !== "object" || parsed === null || Array.isArray(parsed)) {
      return {};
    }
    return parsed as Record<string, T>;
  } catch {
    storageDegraded = true;
    storageWarning = STORAGE_WARNING_TEXT;
    return { ...memoryFallback };
  }
}

function writeJson(key: string, value: unknown): void {
  const storage = getStorage();
  if (!storage) {
    if (typeof window !== "undefined") {
      storageDegraded = true;
      storageWarning = STORAGE_WARNING_TEXT;
    }
    notifyOutboxListeners();
    return;
  }
  try {
    storage.setItem(key, JSON.stringify(value));
    if (storageDegraded) {
      storageDegraded = false;
      storageWarning = null;
    }
  } catch {
    storageDegraded = true;
    storageWarning = STORAGE_WARNING_TEXT;
  }
  notifyOutboxListeners();
}

export function loadStoredOwnerToken(): string | null {
  const storage = getStorage();
  if (!storage) return null;
  try {
    const value = storage.getItem(OWNER_TOKEN_STORAGE_KEY);
    return value && value.trim().length > 0 ? value : null;
  } catch {
    return null;
  }
}

export function saveStoredOwnerToken(token: string): void {
  const storage = getStorage();
  if (!storage) return;
  try {
    storage.setItem(OWNER_TOKEN_STORAGE_KEY, token);
  } catch {
    // Storage full or blocked.
  }
}

export function clearStoredOwnerToken(): void {
  const storage = getStorage();
  if (!storage) return;
  try {
    storage.removeItem(OWNER_TOKEN_STORAGE_KEY);
  } catch {
    // Storage blocked.
  }
}

const inFlightOwnerClaims = new Map<string, Promise<ClaimOwnerLinkResponseDto>>();

/**
 * Claims any anonymous owner token stored in localStorage into the signed-in account.
 * Clears the local anonymous owner token only after the server confirms the claim.
 */
export async function claimStoredOwnerTokenIfSignedIn(
  client: MeetingHudApiClient,
): Promise<ClaimOwnerLinkResponseDto | null> {
  if (!client.hasBearerAuth()) return null;
  const stored = loadStoredOwnerToken();
  if (!stored) return null;

  const existing = inFlightOwnerClaims.get(stored);
  if (existing) return existing;

  const promise = client
    .claimOwnerLink(stored)
    .then((response) => {
      if (loadStoredOwnerToken() === stored) {
        clearStoredOwnerToken();
      }
      client.setOwnerToken(undefined);
      return response;
    })
    .finally(() => {
      inFlightOwnerClaims.delete(stored);
    });

  inFlightOwnerClaims.set(stored, promise);
  return promise;
}

export async function getOrMintOwnerToken(
  client: MeetingHudApiClient,
): Promise<string> {
  if (client.hasBearerAuth()) return "";
  const existing = loadStoredOwnerToken();
  if (existing) {
    client.setOwnerToken(existing);
    return existing;
  }
  const minted = await client.mintOwnerLink();
  saveStoredOwnerToken(minted.ownerToken);
  client.setOwnerToken(minted.ownerToken);
  return minted.ownerToken;
}

export function createBrowserMeetingClient(options?: {
  readonly baseUrl?: string | undefined;
  readonly bearerToken?: string | undefined;
  readonly bearerTokenProvider?: BearerTokenProvider | undefined;
  readonly fetchImpl?: typeof fetch | undefined;
}): MeetingHudApiClient {
  const bearerToken = options?.bearerToken;
  const bearerTokenProvider = options?.bearerTokenProvider;
  const ownerToken =
    bearerToken || bearerTokenProvider ? undefined : (loadStoredOwnerToken() ?? undefined);
  const fetchImpl = options?.fetchImpl ?? (isTauriDesktop() ? createTauriFetch() : undefined);
  return new MeetingHudApiClient({
    baseUrl: options?.baseUrl,
    bearerToken,
    bearerTokenProvider,
    ownerToken,
    fetchImpl,
  });
}

// ── Offline Note Drafts & Pending Operation Queue ────────────────────────────

export interface NoteDraft {
  readonly runId: string;
  readonly noteId: string;
  readonly path: string | null;
  readonly kind: NoteKind;
  readonly body: string;
  readonly revision: number;
  readonly baseRevision?: number | undefined;
  readonly updatedAt: string;
}

export type PendingOpPayload =
  | { readonly type: "events"; readonly events: readonly AppendEventItemDto[] }
  | {
      readonly type: "note";
      readonly noteId: string;
      readonly payload: UpsertNoteRequestDto;
    }
  | {
      readonly type: "rollCall";
      readonly payload: UpsertRollCallRequestDto;
      readonly baseData?: RollCallData | undefined;
    }
  | { readonly type: "ratings"; readonly ratings: readonly RatingUpdateDto[] }
  | { readonly type: "bounds"; readonly payload: UpdateBoundsRequestDto }
  | { readonly type: "finish"; readonly payload: FinishRunRequestDto }
  | { readonly type: "cancel" };

export interface PendingOp {
  readonly opId: string;
  readonly runId: string;
  readonly createdAt: string;
  readonly op: PendingOpPayload;
}

export interface ParkedOp {
  readonly op: PendingOp;
  readonly status: number;
  readonly code: string;
  readonly message: string;
  readonly failedAt: string;
}

export interface FlushPendingOpsResult {
  readonly flushed: number;
  readonly remaining: number;
  readonly parked: number;
  readonly finished?: boolean | undefined;
}

export interface FlushPendingOpsOptions {
  readonly getLatestLocalNoteBody?: (noteId: string) => string | undefined;
  readonly onNoteConflict?: (
    entry: PendingOp,
    mergedBody: string,
    latestSnapshot?: RunSnapshotDto,
    newRevision?: number,
  ) => void;
  readonly onRollCallConflict?: (
    entry: PendingOp,
    mergedData: RollCallData,
    latestSnapshot?: RunSnapshotDto,
    newRevision?: number,
  ) => void;
}

function draftKey(runId: string, noteId: string): string {
  return `${runId}::${noteId}`;
}

export function saveNoteDraft(draft: NoteDraft): void {
  const all = readJsonRecord<NoteDraft>(NOTE_DRAFTS_STORAGE_KEY, memoryNoteDrafts);
  all[draftKey(draft.runId, draft.noteId)] = draft;
  memoryNoteDrafts = { ...all };
  writeJson(NOTE_DRAFTS_STORAGE_KEY, all);
}

export function loadNoteDrafts(runId: string): NoteDraft[] {
  const all = readJsonRecord<NoteDraft>(NOTE_DRAFTS_STORAGE_KEY, memoryNoteDrafts);
  return Object.values(all).filter((draft) => draft.runId === runId);
}

export function clearNoteDraft(runId: string, noteId: string): void {
  const all = readJsonRecord<NoteDraft>(NOTE_DRAFTS_STORAGE_KEY, memoryNoteDrafts);
  const key = draftKey(runId, noteId);
  if (key in all) {
    const next: Record<string, NoteDraft> = {};
    for (const [k, v] of Object.entries(all)) {
      if (k !== key) next[k] = v;
    }
    memoryNoteDrafts = { ...next };
    writeJson(NOTE_DRAFTS_STORAGE_KEY, next);
  }
}

function readPendingOpsArray(): PendingOp[] {
  if (storageDegraded) return [...memoryPendingOps];
  const storage = getStorage();
  if (!storage) return [...memoryPendingOps];
  try {
    const raw = storage.getItem(PENDING_OPS_STORAGE_KEY);
    if (!raw) return [];
    const parsed: unknown = JSON.parse(raw);
    return Array.isArray(parsed) ? (parsed as PendingOp[]) : [];
  } catch {
    storageDegraded = true;
    storageWarning = STORAGE_WARNING_TEXT;
    return [...memoryPendingOps];
  }
}

export function enqueuePendingOp(op: PendingOp): void {
  const queue = readPendingOpsArray();
  queue.push(op);
  memoryPendingOps = [...queue];
  writeJson(PENDING_OPS_STORAGE_KEY, queue);
}

/**
 * Enqueues a note op, replacing any older queued note op for the same run and noteId
 * so stale intermediate keystrokes do not overwrite newer edits.
 */
export function enqueueOrReplaceNoteOp(op: PendingOp): void {
  if (op.op.type !== "note") {
    enqueuePendingOp(op);
    return;
  }
  const targetNoteId = op.op.noteId;
  const queue = readPendingOpsArray().filter(
    (entry) =>
      !(
        entry.runId === op.runId &&
        entry.op.type === "note" &&
        entry.op.noteId === targetNoteId
      ),
  );
  queue.push(op);
  memoryPendingOps = [...queue];
  writeJson(PENDING_OPS_STORAGE_KEY, queue);
}

export function listPendingOps(runId?: string): PendingOp[] {
  const queue = readPendingOpsArray();
  return runId ? queue.filter((entry) => entry.runId === runId) : queue;
}

export function removePendingOp(opId: string): void {
  const next = readPendingOpsArray().filter((entry) => entry.opId !== opId);
  memoryPendingOps = [...next];
  writeJson(PENDING_OPS_STORAGE_KEY, next);
}

function readParkedOpsArray(): ParkedOp[] {
  if (storageDegraded) return [...memoryParkedOps];
  const storage = getStorage();
  if (!storage) return [...memoryParkedOps];
  try {
    const raw = storage.getItem(PARKED_OPS_STORAGE_KEY);
    if (!raw) return [];
    const parsed: unknown = JSON.parse(raw);
    return Array.isArray(parsed) ? (parsed as ParkedOp[]) : [];
  } catch {
    storageDegraded = true;
    storageWarning = STORAGE_WARNING_TEXT;
    return [...memoryParkedOps];
  }
}

export function listParkedOps(runId?: string): ParkedOp[] {
  const parked = readParkedOpsArray();
  return runId ? parked.filter((entry) => entry.op.runId === runId) : parked;
}

function isSameParkedLogicalOp(existing: PendingOp, incoming: PendingOp): boolean {
  if (existing.opId === incoming.opId) return true;
  if (existing.runId !== incoming.runId || existing.op.type !== incoming.op.type) {
    return false;
  }
  if (existing.op.type === "note" && incoming.op.type === "note") {
    return existing.op.noteId === incoming.op.noteId;
  }
  if (
    existing.op.type === "rollCall" ||
    existing.op.type === "finish" ||
    existing.op.type === "cancel"
  ) {
    return true;
  }
  return false;
}

export function parkPendingOp(
  entry: PendingOp,
  error: MeetingApiError,
  failedAt = new Date().toISOString(),
): ParkedOp {
  const parkedEntry: ParkedOp = {
    op: entry,
    status: error.status,
    code: error.code,
    message: error.message,
    failedAt,
  };
  const rest = readParkedOpsArray().filter(
    (item) => !isSameParkedLogicalOp(item.op, entry),
  );
  rest.push(parkedEntry);
  memoryParkedOps = [...rest];
  writeJson(PARKED_OPS_STORAGE_KEY, rest);
  return parkedEntry;
}

export function dismissParkedOp(opId: string): void {
  const all = readParkedOpsArray();
  const target = all.find((item) => item.op.opId === opId);
  const next = all.filter((item) => item.op.opId !== opId);
  memoryParkedOps = [...next];
  writeJson(PARKED_OPS_STORAGE_KEY, next);
  if (target && target.op.op.type === "note") {
    clearNoteDraft(target.op.runId, target.op.op.noteId);
  }
}

export function retryParkedOp(opId: string): PendingOp | null {
  const all = readParkedOpsArray();
  const target = all.find((item) => item.op.opId === opId);
  if (!target) return null;
  const remaining = all.filter((item) => item.op.opId !== opId);
  memoryParkedOps = [...remaining];
  writeJson(PARKED_OPS_STORAGE_KEY, remaining);
  enqueuePendingOp(target.op);
  return target.op;
}

/** Preserves both remote and local note bodies when two devices edit the same note concurrently. */
export function mergeConflictingNoteBodies(
  remoteBody: string,
  localBody: string,
): string {
  const remoteTrimmed = remoteBody.trim();
  const localTrimmed = localBody.trim();
  if (remoteTrimmed === localTrimmed) return remoteBody;
  if (remoteTrimmed.length === 0) return localBody;
  if (localTrimmed.length === 0) return remoteBody;
  if (remoteBody.includes(localTrimmed)) return remoteBody;
  if (localBody.includes(remoteTrimmed)) return localBody;
  return `${remoteBody.trimEnd()}\n\n--- Unsynced local edit ---\n${localBody.trimStart()}`;
}

function dedupeStrings(items: readonly string[]): string[] {
  const seen = new Set<string>();
  const out: string[] = [];
  for (const item of items) {
    const key = item.trim().toLowerCase();
    if (!key || seen.has(key)) continue;
    seen.add(key);
    out.push(item);
  }
  return out;
}

/** Merges concurrent roll-call updates across two devices without losing added guests or attendance changes. */
export function mergeConflictingRollCall(
  remote: RollCallData,
  local: RollCallData,
  base?: RollCallData,
): RollCallData {
  const original = dedupeStrings([...remote.original, ...local.original]);
  const additional = dedupeStrings([...remote.additional, ...local.additional]);
  const allNames = dedupeStrings([...original, ...additional]);

  const remotePresent = new Set(remote.present.map((n) => n.toLowerCase()));
  const localPresent = new Set(local.present.map((n) => n.toLowerCase()));
  const basePresent = base ? new Set(base.present.map((n) => n.toLowerCase())) : null;
  const baseAll = base
    ? new Set([...base.original, ...base.additional].map((n) => n.toLowerCase()))
    : null;

  const present: string[] = [];
  for (const name of allNames) {
    const key = name.toLowerCase();
    const inRemote = remotePresent.has(key);
    const inLocal = localPresent.has(key);
    if (basePresent && baseAll) {
      const existedInBase = baseAll.has(key);
      const wasInBase = basePresent.has(key);
      if (!existedInBase) {
        if (inRemote || inLocal) present.push(name);
      } else if (inLocal !== wasInBase) {
        if (inLocal) present.push(name);
      } else if (inRemote) {
        present.push(name);
      }
    } else if (inRemote || inLocal) {
      present.push(name);
    }
  }

  return { original, present, additional };
}

async function replayPendingOp(
  client: MeetingHudApiClient,
  entry: PendingOp,
): Promise<void> {
  switch (entry.op.type) {
    case "events":
      await client.appendEvents(entry.runId, entry.op.events);
      return;
    case "note":
      await client.upsertNote(entry.runId, entry.op.noteId, entry.op.payload);
      return;
    case "rollCall":
      await client.upsertRollCall(entry.runId, entry.op.payload);
      return;
    case "ratings":
      await client.updateRatings(entry.runId, entry.op.ratings);
      return;
    case "bounds":
      await client.updateBounds(entry.runId, entry.op.payload);
      return;
    case "finish":
      await client.finishRun(entry.runId, entry.op.payload);
      return;
    case "cancel":
      await client.deleteRun(entry.runId);
      return;
  }
}

function clearDraftIfAcknowledged(
  runId: string,
  noteId: string,
  acknowledgedBody: string,
  acknowledgedRevision: number,
): void {
  const current = loadNoteDrafts(runId).find((draft) => draft.noteId === noteId);
  if (
    current &&
    (current.body === acknowledgedBody || current.revision <= acknowledgedRevision)
  ) {
    clearNoteDraft(runId, noteId);
  }
}

export async function flushPendingOps(
  client: MeetingHudApiClient,
  runId: string,
  options?: FlushPendingOpsOptions,
): Promise<FlushPendingOpsResult> {
  const pending = listPendingOps(runId);
  let flushed = 0;
  let parked = 0;
  let finished = false;

  for (const entry of pending) {
    try {
      await replayPendingOp(client, entry);
      removePendingOp(entry.opId);
      if (entry.op.type === "note") {
        clearDraftIfAcknowledged(
          runId,
          entry.op.noteId,
          entry.op.payload.body,
          entry.op.payload.revision,
        );
      }
      if (entry.op.type === "finish") {
        finished = true;
      }
      flushed += 1;
    } catch (err) {
      if (err instanceof MeetingApiError && err.isTransient) {
        break;
      }
      // F97: Never treat 401 as an immediate permanent refusal — renew Bearer token and retry once before parking.
      if (err instanceof MeetingApiError && err.isUnauthorized) {
        if (client.hasBearerAuth()) {
          const renewed = await client.refreshBearerToken().catch(() => undefined);
          if (renewed) {
            try {
              await replayPendingOp(client, entry);
              removePendingOp(entry.opId);
              if (entry.op.type === "note") {
                clearDraftIfAcknowledged(
                  runId,
                  entry.op.noteId,
                  entry.op.payload.body,
                  entry.op.payload.revision,
                );
              }
              if (entry.op.type === "finish") {
                finished = true;
              }
              flushed += 1;
              continue;
            } catch (retryErr) {
              if (retryErr instanceof MeetingApiError && retryErr.isTransient) {
                break;
              }
              if (retryErr instanceof MeetingApiError) {
                removePendingOp(entry.opId);
                parkPendingOp(entry, retryErr, client.serverNow().toISOString());
                parked += 1;
                continue;
              }
              throw retryErr;
            }
          }
        }
        removePendingOp(entry.opId);
        parkPendingOp(entry, err, client.serverNow().toISOString());
        parked += 1;
        continue;
      }
      if (
        err instanceof MeetingApiError &&
        err.isConflict &&
        !err.isRunFinished &&
        entry.op.type === "note"
      ) {
        const noteOp = entry.op;
        try {
          let latest: RunSnapshotDto | undefined;
          let serverNote = err.conflictData?.note;
          if (!serverNote) {
            latest = await client.getRun(runId);
            serverNote = latest.notes.find(
              (note) =>
                note.id === noteOp.noteId ||
                (noteOp.payload.kind === "item" &&
                  note.kind === "item" &&
                  note.path === noteOp.payload.path),
            );
          }
          const latestDraft = loadNoteDrafts(runId).find(
            (draft) => draft.noteId === noteOp.noteId,
          );
          const localBody =
            options?.getLatestLocalNoteBody?.(noteOp.noteId) ??
            latestDraft?.body ??
            noteOp.payload.body;
          const mergedBody = mergeConflictingNoteBodies(
            serverNote?.body ?? "",
            localBody,
          );
          const nextRevision =
            Math.max(serverNote?.revision ?? 0, noteOp.payload.revision) + 1;
          const targetNoteId = serverNote?.id ?? noteOp.noteId;
          await client.upsertNote(runId, targetNoteId, {
            ...noteOp.payload,
            body: mergedBody,
            revision: nextRevision,
          });
          removePendingOp(entry.opId);
          // Only clear the draft if the user hasn't typed even newer text during the conflict retry.
          const postRetryLocal =
            options?.getLatestLocalNoteBody?.(noteOp.noteId) ??
            loadNoteDrafts(runId).find((d) => d.noteId === noteOp.noteId)?.body;
          if (!postRetryLocal || postRetryLocal === localBody || postRetryLocal === mergedBody) {
            clearNoteDraft(runId, noteOp.noteId);
          }
          flushed += 1;
          options?.onNoteConflict?.(entry, mergedBody, latest, nextRevision);
          continue;
        } catch (conflictErr) {
          if (conflictErr instanceof MeetingApiError && conflictErr.isTransient) {
            break;
          }
          if (
            conflictErr instanceof MeetingApiError &&
            (conflictErr.isPermanentRefusal || conflictErr.isUnauthorized)
          ) {
            removePendingOp(entry.opId);
            parkPendingOp(entry, conflictErr, client.serverNow().toISOString());
            parked += 1;
            continue;
          }
          throw conflictErr;
        }
      }
      if (
        err instanceof MeetingApiError &&
        err.isConflict &&
        !err.isRunFinished &&
        entry.op.type === "rollCall"
      ) {
        const rollCallOp = entry.op;
        try {
          let latest: RunSnapshotDto | undefined;
          let serverRollCall = err.conflictData?.rollCall;
          if (!serverRollCall) {
            latest = await client.getRun(runId);
            serverRollCall = latest.rollCall;
          }
          const mergedData = serverRollCall
            ? mergeConflictingRollCall(
                serverRollCall.data,
                rollCallOp.payload.data,
                rollCallOp.baseData,
              )
            : rollCallOp.payload.data;
          const nextRevision =
            Math.max(serverRollCall?.revision ?? 0, rollCallOp.payload.revision) + 1;
          await client.upsertRollCall(runId, {
            data: mergedData,
            revision: nextRevision,
          });
          removePendingOp(entry.opId);
          flushed += 1;
          options?.onRollCallConflict?.(entry, mergedData, latest, nextRevision);
          continue;
        } catch (conflictErr) {
          if (conflictErr instanceof MeetingApiError && conflictErr.isTransient) {
            break;
          }
          if (
            conflictErr instanceof MeetingApiError &&
            (conflictErr.isPermanentRefusal || conflictErr.isUnauthorized)
          ) {
            removePendingOp(entry.opId);
            parkPendingOp(entry, conflictErr, client.serverNow().toISOString());
            parked += 1;
            continue;
          }
          throw conflictErr;
        }
      }
      if (err instanceof MeetingApiError && err.isPermanentRefusal) {
        removePendingOp(entry.opId);
        parkPendingOp(entry, err, client.serverNow().toISOString());
        parked += 1;
        continue;
      }
      throw err;
    }
  }

  return {
    flushed,
    remaining: listPendingOps(runId).length,
    parked,
    ...(finished ? { finished: true } : {}),
  };
}

// ── TanStack Query Keys & Hooks ──────────────────────────────────────────────

export const meetingQueryKeys = {
  library: () => ["meeting-hud", "library"] as const,
  types: () => ["meeting-hud", "types"] as const,
  type: (id: string) => ["meeting-hud", "types", id] as const,
  run: (id: string) => ["meeting-hud", "runs", id] as const,
  sharedRun: (token: string) => ["meeting-hud", "share", token] as const,
};

export function useMeetingLibrary(
  client: MeetingHudApiClient,
  enabled = true,
): UseQueryResult<LibraryViewDto, MeetingApiError> {
  return useQuery<LibraryViewDto, MeetingApiError>({
    queryKey: meetingQueryKeys.library(),
    queryFn: () => client.getLibrary(),
    enabled,
  });
}

export function useMeetingType(
  client: MeetingHudApiClient,
  id: string | undefined,
): UseQueryResult<MeetingTypeResponseDto, MeetingApiError> {
  return useQuery<MeetingTypeResponseDto, MeetingApiError>({
    queryKey: meetingQueryKeys.type(id ?? ""),
    queryFn: () => client.getMeetingType(id ?? ""),
    enabled: Boolean(id),
  });
}

export function useMeetingRun(
  client: MeetingHudApiClient,
  id: string | undefined,
  sinceSeq?: number,
): UseQueryResult<RunSnapshotDto, MeetingApiError> {
  return useQuery<RunSnapshotDto, MeetingApiError>({
    queryKey: meetingQueryKeys.run(id ?? ""),
    queryFn: () => client.getRun(id ?? "", sinceSeq),
    enabled: Boolean(id),
  });
}

export function useSharedMeetingRun(
  client: MeetingHudApiClient,
  token: string | undefined,
  sinceSeq?: number,
  refetchInterval: number | false = DEFAULT_SHARED_POLL_MS,
): UseQueryResult<RunSnapshotDto, MeetingApiError> {
  return useQuery<RunSnapshotDto, MeetingApiError>({
    queryKey: meetingQueryKeys.sharedRun(token ?? ""),
    queryFn: () => client.getSharedRun(token ?? "", sinceSeq),
    enabled: Boolean(token),
    refetchInterval,
  });
}

export interface MeetingMutations {
  readonly saveType: UseMutationResult<
    MeetingTypeResponseDto,
    MeetingApiError,
    { readonly id: string; readonly payload: SaveMeetingTypeRequestDto }
  >;
  readonly deleteType: UseMutationResult<undefined, MeetingApiError, string>;
  readonly createRun: UseMutationResult<
    CreateRunResponseDto,
    MeetingApiError,
    CreateRunRequestDto
  >;
  readonly updateBounds: UseMutationResult<
    RunResponseDto,
    MeetingApiError,
    { readonly runId: string; readonly payload: UpdateBoundsRequestDto }
  >;
  readonly appendEvents: UseMutationResult<
    AppendEventsResponseDto,
    MeetingApiError,
    { readonly runId: string; readonly events: readonly AppendEventItemDto[] }
  >;
  readonly upsertNote: UseMutationResult<
    NoteResponseDto,
    MeetingApiError,
    {
      readonly runId: string;
      readonly noteId: string;
      readonly payload: UpsertNoteRequestDto;
    }
  >;
  readonly upsertRollCall: UseMutationResult<
    RollCallResponseDto,
    MeetingApiError,
    { readonly runId: string; readonly payload: UpsertRollCallRequestDto }
  >;
  readonly updateRatings: UseMutationResult<
    RatingsResponseDto,
    MeetingApiError,
    { readonly runId: string; readonly ratings: readonly RatingUpdateDto[] }
  >;
  readonly finishRun: UseMutationResult<
    FinishRunResponseDto,
    MeetingApiError,
    { readonly runId: string; readonly payload: FinishRunRequestDto }
  >;
  readonly createShareLink: UseMutationResult<
    ShareLinkResponseDto,
    MeetingApiError,
    string
  >;
  readonly rotateShareLink: UseMutationResult<
    ShareLinkResponseDto,
    MeetingApiError,
    string
  >;
  readonly deleteRun: UseMutationResult<undefined, MeetingApiError, string>;
}

export function useMeetingMutations(
  client: MeetingHudApiClient,
): MeetingMutations {
  const queryClient = useQueryClient();

  const invalidateLibraryAndTypes = async (): Promise<void> => {
    await Promise.all([
      queryClient.invalidateQueries({ queryKey: meetingQueryKeys.library() }),
      queryClient.invalidateQueries({ queryKey: meetingQueryKeys.types() }),
    ]);
  };

  const saveType = useMutation<
    MeetingTypeResponseDto,
    MeetingApiError,
    { readonly id: string; readonly payload: SaveMeetingTypeRequestDto }
  >({
    mutationFn: ({ id, payload }) => client.saveMeetingType(id, payload),
    onSuccess: async (_data, vars) => {
      await Promise.all([
        invalidateLibraryAndTypes(),
        queryClient.invalidateQueries({ queryKey: meetingQueryKeys.type(vars.id) }),
      ]);
    },
  });

  const deleteType = useMutation<undefined, MeetingApiError, string>({
    mutationFn: async (id) => {
      await client.deleteMeetingType(id);
      return undefined;
    },
    onSuccess: invalidateLibraryAndTypes,
  });

  const createRun = useMutation<
    CreateRunResponseDto,
    MeetingApiError,
    CreateRunRequestDto
  >({
    mutationFn: (payload) => client.createRun(payload),
    onSuccess: () =>
      queryClient.invalidateQueries({ queryKey: meetingQueryKeys.library() }),
  });

  const updateBounds = useMutation<
    RunResponseDto,
    MeetingApiError,
    { readonly runId: string; readonly payload: UpdateBoundsRequestDto }
  >({
    mutationFn: ({ runId, payload }) => client.updateBounds(runId, payload),
    onSuccess: (_data, vars) =>
      queryClient.invalidateQueries({ queryKey: meetingQueryKeys.run(vars.runId) }),
  });

  const appendEvents = useMutation<
    AppendEventsResponseDto,
    MeetingApiError,
    { readonly runId: string; readonly events: readonly AppendEventItemDto[] }
  >({
    mutationFn: ({ runId, events }) => client.appendEvents(runId, events),
    onSuccess: (_data, vars) =>
      queryClient.invalidateQueries({ queryKey: meetingQueryKeys.run(vars.runId) }),
  });

  const upsertNote = useMutation<
    NoteResponseDto,
    MeetingApiError,
    {
      readonly runId: string;
      readonly noteId: string;
      readonly payload: UpsertNoteRequestDto;
    }
  >({
    mutationFn: ({ runId, noteId, payload }) =>
      client.upsertNote(runId, noteId, payload),
    onSuccess: (_data, vars) =>
      queryClient.invalidateQueries({ queryKey: meetingQueryKeys.run(vars.runId) }),
  });

  const upsertRollCall = useMutation<
    RollCallResponseDto,
    MeetingApiError,
    { readonly runId: string; readonly payload: UpsertRollCallRequestDto }
  >({
    mutationFn: ({ runId, payload }) => client.upsertRollCall(runId, payload),
    onSuccess: (_data, vars) =>
      queryClient.invalidateQueries({ queryKey: meetingQueryKeys.run(vars.runId) }),
  });

  const updateRatings = useMutation<
    RatingsResponseDto,
    MeetingApiError,
    { readonly runId: string; readonly ratings: readonly RatingUpdateDto[] }
  >({
    mutationFn: ({ runId, ratings }) => client.updateRatings(runId, ratings),
    onSuccess: (_data, vars) =>
      queryClient.invalidateQueries({ queryKey: meetingQueryKeys.run(vars.runId) }),
  });

  const finishRun = useMutation<
    FinishRunResponseDto,
    MeetingApiError,
    { readonly runId: string; readonly payload: FinishRunRequestDto }
  >({
    mutationFn: ({ runId, payload }) => client.finishRun(runId, payload),
    onSuccess: async (_data, vars) => {
      await Promise.all([
        queryClient.invalidateQueries({ queryKey: meetingQueryKeys.run(vars.runId) }),
        queryClient.invalidateQueries({ queryKey: meetingQueryKeys.library() }),
      ]);
    },
  });

  const createShareLink = useMutation<ShareLinkResponseDto, MeetingApiError, string>({
    mutationFn: (runId) => client.createShareLink(runId),
  });

  const rotateShareLink = useMutation<ShareLinkResponseDto, MeetingApiError, string>({
    mutationFn: (runId) => client.rotateShareLink(runId),
  });

  const deleteRun = useMutation<undefined, MeetingApiError, string>({
    mutationFn: async (runId) => {
      await client.deleteRun(runId);
      return undefined;
    },
    onSuccess: async (_data, runId) => {
      queryClient.removeQueries({ queryKey: meetingQueryKeys.run(runId) });
      await queryClient.invalidateQueries({ queryKey: meetingQueryKeys.library() });
    },
  });

  return {
    saveType,
    deleteType,
    createRun,
    updateBounds,
    appendEvents,
    upsertNote,
    upsertRollCall,
    updateRatings,
    finishRun,
    createShareLink,
    rotateShareLink,
    deleteRun,
  };
}
