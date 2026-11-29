export type Id = string | number;

export interface Destination {
  id: Id;
  name: string;
  path: string;
}

export interface Download {
  id: Id;
  ident: string;
  sourceUrl: string;
  name: string;
  sizeBytes: number;
  pathId: Id | null;
  status: 'queued' | 'downloading' | 'downloaded' | 'uploading' | 'completed' | 'failed';
  round: number;
  attempt: number;
  bytesDone: number;
  speed: number;
  eta: number | null;
  error: string | null;
  failedStage: 'download' | 'upload' | null;
  destPath: string | null;
}

export class HttpError extends Error {
  readonly status: number;

  constructor(status: number, message: string) {
    super(message);
    this.status = status;
  }
}

export function errorMessage(error: unknown): string {
  return error instanceof Error ? error.message : 'The request could not be completed.';
}

async function request(path: string, method: string, signal: AbortSignal, data?: object) {
  const response = await fetch(`/api${path}`, {
    method, signal, credentials: 'same-origin', cache: 'no-store',
    headers: data ? { Accept: 'application/json', 'Content-Type': 'application/json' } : { Accept: 'application/json' },
    ...(data ? { body: JSON.stringify(data) } : {}),
  });
  if (!response.ok) {
    const body: unknown = await response.json().catch(() => null);
    const detail = body && typeof body === 'object' && 'error' in body && typeof body.error === 'string'
      ? body.error : '';
    throw new HttpError(response.status, detail || `Request failed (HTTP ${response.status}).`);
  }
  return response;
}

export async function read<T>(path: string, signal: AbortSignal): Promise<T> {
  return (await request(path, 'GET', signal)).json() as Promise<T>;
}

export async function change(path: string, method: 'POST' | 'PATCH' | 'DELETE', signal: AbortSignal, data?: object) {
  await request(path, method, signal, data);
}
