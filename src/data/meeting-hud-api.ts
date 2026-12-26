/**
 * Typed HTTP API client, owner-token storage (SSR-safe) and TanStack Query hooks for the
 * Done When Meeting HUD API. Unsent changes live in `meeting-outbox.ts`.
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
import { hostStorage, type KeyValueStorage } from "../lib/app-host";
import type {
  FinishSummary,
  NoteKind,
  RollCallData,
  TimingEventType,
} from "../lib/meeting-hud-core";

// ── Constants ─────────────────────────────────────────────────────────────────

export const OWNER_TOKEN_HEADER = "X-DoneWhen-Owner-Token";
export const OWNER_TOKEN_STORAGE_KEY = "done-when:owner-token";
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
  /** The revision last received from the server; 0 when it had no such note. */
  readonly baseRevision: number;
}

export interface NoteResponseDto {
  readonly note: RunNoteDto;
  readonly changeSeq: number;
  readonly serverTime: string;
}

export interface UpsertRollCallRequestDto {
  readonly data: RollCallData;
  /** The revision last received from the server; 0 when it had no roll call. */
  readonly baseRevision: number;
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
    options?: ErrorOptions,
  ) {
    super(message, options);
    this.name = "MeetingApiError";
    this.status = status;
    this.code = code;
    this.conflictData = conflictData;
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

  /** Worth trying again later: no answer arrived, sign-in could not be renewed, or the server is busy. */
  get isTransient(): boolean {
    return this.status === 0 || this.status === 429 || this.status >= 500;
  }

  /** The server answered that this request can never succeed, however often it is sent. */
  get isPermanentRefusal(): boolean {
    return this.status >= 400 && this.status < 500 && ![401, 408, 429].includes(this.status);
  }
}

// ── HTTP Client ──────────────────────────────────────────────────────────────

/** A request with no answer by now is given up, so one stuck request never blocks later saves. */
const REQUEST_TIMEOUT_MS = 15_000;

/** Marks changes made with this browser's own owner link, before anyone signed in. */
const LINK_OWNER_KEY = "link";

export type BearerTokenProvider = (options?: {
  readonly forceRefresh?: boolean;
}) => Promise<string | undefined>;

export interface MeetingHudApiClientOptions {
  readonly baseUrl?: string | undefined;
  readonly bearerToken?: string | undefined;
  readonly bearerTokenProvider?: BearerTokenProvider | undefined;
  readonly ownerToken?: string | undefined;
  /** Identifies the signed-in account, so changes queued by one account are never sent by another. */
  readonly accountKey?: string | undefined;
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

function noAnswerError(cause: unknown): MeetingApiError {
  const timedOut = cause instanceof DOMException && cause.name === "TimeoutError";
  const detail = cause instanceof Error ? cause.message : "Network request failed";
  return new MeetingApiError(
    0,
    "network_error",
    timedOut ? "The server took too long to answer." : detail,
    undefined,
    { cause },
  );
}

export class MeetingHudApiClient {
  private readonly baseUrl: string;
  private readonly bearerToken: string | undefined;
  private readonly bearerTokenProvider: BearerTokenProvider | undefined;
  private ownerToken: string | undefined;
  private readonly accountKey: string | undefined;
  private linkClaimPending = false;
  private readonly fetchImpl: typeof fetch;
  private serverTimeOffsetMs = 0;

  constructor(options: MeetingHudApiClientOptions = {}) {
    this.baseUrl = (options.baseUrl ?? "").replace(/\/+$/, "");
    this.bearerToken = options.bearerToken;
    this.bearerTokenProvider = options.bearerTokenProvider;
    this.ownerToken = options.ownerToken;
    this.accountKey = options.accountKey;
    this.fetchImpl = options.fetchImpl ?? globalThis.fetch.bind(globalThis);
  }

  hasBearerAuth(): boolean {
    return Boolean(this.bearerToken || this.bearerTokenProvider);
  }

  /** Who a change queued now belongs to. */
  get ownerKey(): string | undefined {
    return this.hasBearerAuth() ? this.accountKey : LINK_OWNER_KEY;
  }

  /** While true, this browser's own meetings have not joined the signed-in account yet. */
  setLinkClaimPending(pending: boolean): void {
    this.linkClaimPending = pending;
  }

  /** A change queued by an account that is not signed in now; it waits for that account. */
  isFromOtherAccount(op: { readonly owner?: string | undefined }): boolean {
    return op.owner !== undefined && op.owner !== LINK_OWNER_KEY && op.owner !== this.ownerKey;
  }

  canSend(op: { readonly owner?: string | undefined }): boolean {
    const awaitsClaim = this.hasBearerAuth() && this.linkClaimPending && op.owner !== this.accountKey;
    return !awaitsClaim && !this.isFromOtherAccount(op);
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
      let fresh: string | undefined;
      try {
        fresh = await this.bearerTokenProvider(forceRefresh ? { forceRefresh: true } : undefined);
      } catch (cause) {
        // Never fall back to an unsigned request: the server would refuse it for good.
        throw new MeetingApiError(
          0,
          "sign_in_unavailable",
          "Your sign-in could not be renewed. Changes are kept here and sent when it works again.",
          undefined,
          { cause },
        );
      }
      if (fresh && fresh.trim().length > 0) return fresh.trim();
    }
    return this.bearerToken;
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
        // Meetings made before signing in must belong to the account before anything asks for them.
        await claimBeforeRequest(this);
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
      signal: AbortSignal.timeout(REQUEST_TIMEOUT_MS),
    };
    if (options.body !== undefined) {
      init.body = JSON.stringify(options.body);
    }

    let response: Response;
    try {
      response = await this.fetchImpl(url, init);
    } catch (err) {
      throw noAnswerError(err);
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

    let raw: string;
    try {
      raw = await response.text();
    } catch (err) {
      throw noAnswerError(err);
    }
    if (options.expectText) return raw as T;

    let data: unknown;
    try {
      data = JSON.parse(raw);
    } catch (cause) {
      throw new MeetingApiError(
        0,
        "network_error",
        "The server's answer did not arrive in full.",
        undefined,
        { cause },
      );
    }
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
    const headers = { [OWNER_TOKEN_HEADER]: ownerToken };
    const claim = (bearer: string | undefined): Promise<ClaimOwnerLinkResponseDto> =>
      this.request<ClaimOwnerLinkResponseDto>("/api/v1/owner-links/claim", {
        method: "POST",
        headers: bearer ? { ...headers, Authorization: `Bearer ${bearer}` } : headers,
        omitAuth: true,
      });
    try {
      return await claim(await this.resolveBearerToken());
    } catch (error) {
      if (!(error instanceof MeetingApiError && error.isUnauthorized && this.bearerTokenProvider)) throw error;
      return claim(await this.resolveBearerToken(true));
    }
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

// ── SSR-Safe Browser Storage ──────────

function getStorage(): KeyValueStorage | null {
  if (typeof window === "undefined") return null;
  try {
    return hostStorage(window.localStorage);
  } catch {
    return null;
  }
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

  client.setLinkClaimPending(true);
  let promise = inFlightOwnerClaims.get(stored);
  if (!promise) {
    promise = startOwnerLinkClaim(client, stored);
    inFlightOwnerClaims.set(stored, promise);
  }
  try {
    const claimed = await promise;
    client.setLinkClaimPending(false);
    client.setOwnerToken(undefined);
    return claimed;
  } catch (err) {
    client.setLinkClaimPending(err instanceof MeetingApiError && err.isTransient);
    throw err;
  }
}

function startOwnerLinkClaim(
  client: MeetingHudApiClient,
  stored: string,
): Promise<ClaimOwnerLinkResponseDto> {
  return client
    .claimOwnerLink(stored)
    .then((response) => {
      if (loadStoredOwnerToken() === stored) {
        clearStoredOwnerToken();
      }
      return response;
    })
    .finally(() => {
      inFlightOwnerClaims.delete(stored);
    });
}

/** Links the server refused to claim, e.g. another account's; asking again cannot help. */
const unclaimableOwnerTokens = new Set<string>();

async function claimBeforeRequest(client: MeetingHudApiClient): Promise<void> {
  const stored = loadStoredOwnerToken();
  if (!stored || unclaimableOwnerTokens.has(stored)) return;
  try {
    await claimStoredOwnerTokenIfSignedIn(client);
  } catch (error) {
    if (!(error instanceof MeetingApiError && error.isPermanentRefusal)) throw error;
    unclaimableOwnerTokens.add(stored);
  }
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
  readonly accountKey?: string | undefined;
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
    accountKey: options?.accountKey,
    ownerToken,
    fetchImpl,
  });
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
  enabled = true,
): UseQueryResult<MeetingTypeResponseDto, MeetingApiError> {
  return useQuery<MeetingTypeResponseDto, MeetingApiError>({
    queryKey: meetingQueryKeys.type(id ?? ""),
    queryFn: () => client.getMeetingType(id ?? ""),
    enabled: enabled && Boolean(id),
  });
}

export function useMeetingRun(
  client: MeetingHudApiClient,
  id: string | undefined,
  enabled = true,
): UseQueryResult<RunSnapshotDto, MeetingApiError> {
  return useQuery<RunSnapshotDto, MeetingApiError>({
    queryKey: meetingQueryKeys.run(id ?? ""),
    queryFn: () => client.getRun(id ?? ""),
    enabled: enabled && Boolean(id),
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
    onSuccess: (_data, id) => {
      queryClient.removeQueries({ queryKey: meetingQueryKeys.type(id) });
      void invalidateLibraryAndTypes();
    },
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
    onSuccess: (_data, runId) => {
      queryClient.removeQueries({ queryKey: meetingQueryKeys.run(runId) });
      void queryClient.invalidateQueries({ queryKey: meetingQueryKeys.library() });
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
