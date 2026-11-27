import { useCallback, useEffect, useState } from 'react';

// The shapes the backend returns (see internal/docs/openapi.yaml).
export type Referral = { id: string; patientId: string; specialty: string; receivedAt: string; reason: string };
export type Patient = { id: string; name: string; dateOfBirth: string; phone: string | null };
export type Document = { id: string; patientId: string; referralId: string; title: string; text: string };
export type Task = { id: string; referralId: string; title: string; note: string; createdAt: string; createdBy: string };
export type TaskResult = { task: Task; replayed: boolean };
export type Role = 'coordinator' | 'viewer';
export type Session = { userId: string; clinicId: string; clinicName: string; role: Role; canWrite: boolean };
export type ReviewStatus = 'not_started' | 'in_progress' | 'reviewed';
export type WorklistItem = {
  id: string;
  patient: { id: string; name: string; dateOfBirth: string } | null;
  specialty: string;
  receivedAt: string;
  reason: string;
  reviewStatus: ReviewStatus;
};
export type CacheInfo = { status: 'hit' | 'miss' | 'refreshed' | 'unavailable'; fetchedAt: string; ttlSeconds: number };
export type Worklist = { items: WorklistItem[]; total: number; cache: CacheInfo };
export type ReadinessCheck = { name: 'reason' | 'phone' | 'letter'; result: 'ok' | 'missing' | 'unknown'; message: string };
export type Readiness = { status: 'ready' | 'needs_information' | 'unknown'; checks: ReadinessCheck[] };
export type Review = { status: 'in_progress' | 'reviewed'; note: string; version: number; updatedBy: string; updatedAt: string };
export type ReferralDetail = { referral: Referral; patient: Patient | null; documents: Document[]; readiness: Readiness; review: Review | null };
export type TaskOperation = {
  idempotencyKey?: string;
  state: 'pending' | 'uncertain' | 'confirmed' | 'rejected';
  title: string;
  note: string;
  task: Task | null;
  mine: boolean;
  createdAt: string;
  updatedAt: string;
};

// An error from the backend. code is the machine-readable code (for example "forbidden" or "outcome_unknown");
// status 0 means the server could not be reached at all.
export class ApiError extends Error {
  constructor(public status: number, public code: string, message: string) {
    super(message);
  }
}

type Options = { method?: string; body?: unknown; headers?: Record<string, string>; signal?: AbortSignal };

// call sends one request as the signed-in identity. The token is the platform credential; the backend works out the
// clinic and role from it, so nothing about scope is ever sent from here.
export async function call<T>(token: string, path: string, options: Options = {}): Promise<T> {
  let response: Response;
  try {
    response = await fetch(path, {
      method: options.method ?? 'GET',
      signal: options.signal,
      headers: {
        Authorization: `Bearer ${token}`,
        ...(options.body === undefined ? {} : { 'Content-Type': 'application/json' }),
        ...options.headers,
      },
      body: options.body === undefined ? undefined : JSON.stringify(options.body),
    });
  } catch (error) {
    if (error instanceof DOMException && error.name === 'AbortError') throw error;
    throw new ApiError(0, 'network', 'The server could not be reached.');
  }
  const text = await response.text();
  let payload: unknown = null;
  try {
    payload = text ? JSON.parse(text) : null;
  } catch {
    // Not JSON (for example a proxy error page): reported below with the status.
  }
  if (!response.ok) {
    const failure = (payload ?? {}) as { code?: string; error?: string };
    throw new ApiError(response.status, failure.code ?? 'error', failure.error ?? `The request failed (${response.status}).`);
  }
  return payload as T;
}

export function isAbort(error: unknown): boolean {
  return error instanceof DOMException && error.name === 'AbortError';
}

export type Loaded<T> =
  | { state: 'loading' }
  | { state: 'error'; error: ApiError }
  | { state: 'ready'; data: T };

// useLoad fetches a path whenever the path or the identity changes, and again when reload is called. A request that is
// no longer wanted (the identity or path changed, or the component went away) is aborted and its answer ignored, so a
// slow response for a previous identity can never replace the current one.
export function useLoad<T>(token: string, path: string | null): [Loaded<T>, () => void] {
  const [result, setResult] = useState<Loaded<T>>({ state: 'loading' });
  const [version, setVersion] = useState(0);
  useEffect(() => {
    if (path === null) return;
    const controller = new AbortController();
    setResult(previous => (previous.state === 'ready' ? previous : { state: 'loading' }));
    call<T>(token, path, { signal: controller.signal }).then(
      data => setResult({ state: 'ready', data }),
      error => {
        if (!isAbort(error)) setResult({ state: 'error', error: error as ApiError });
      },
    );
    return () => controller.abort();
  }, [token, path, version]);
  const reload = useCallback(() => setVersion(v => v + 1), []);
  return [result, reload];
}
