/** The tape format, as written by the Go proxy. Keep in step with proxy/internal/tape/tape.go. */
export type Json = null | boolean | number | string | Json[] | { [key: string]: Json };

export interface Usage { input: number; output: number; cacheRead?: number; cacheWrite5m?: number; cacheWrite1h?: number }
export interface Chunk { atMs: number; text?: string; base64?: string }
export interface TapeRequest { method: string; path: string; body?: Json }
export interface TapeResponse { status: number; contentType?: string; chunks: Chunk[] }
export interface Call {
  key: string;
  at: string;
  provider: string;
  model?: string;
  request: TapeRequest;
  response: TapeResponse;
  usage?: Usage;
  costUsd?: number;
}
export interface Tape { version: 1; calls: Call[] }

export function parseTape(text: string, name = 'tape'): Tape {
  let value: unknown;
  try { value = JSON.parse(text); } catch { throw new Error(`${name} is not valid JSON`); }
  const tape = value as Partial<Tape> | null;
  if (typeof tape !== 'object' || tape === null || !Array.isArray(tape.calls)) throw new Error(`${name} is not a Tapedeck tape`);
  if (tape.version !== 1) throw new Error(`${name} has version ${String(tape.version)}, but this tool reads version 1`);
  // Everything that reads a tape relies on these, so a tape edited by hand fails here with its name.
  for (const [i, call] of (tape.calls as unknown[]).entries()) {
    const c = call as Partial<Call> | null;
    if (!isObject(c) || !isObject(c.request) || !isObject(c.response) || typeof c.response.status !== 'number' || !Array.isArray(c.response.chunks)) {
      throw new Error(`${name} is damaged: call ${i + 1} has no complete request and response`);
    }
  }
  return tape as Tape;
}

export const isObject = (v: unknown): v is { [key: string]: Json } => typeof v === 'object' && v !== null && !Array.isArray(v);

/** The text of a response up to a moment in time. Binary pieces are left out. */
export const bodyText = (response: TapeResponse, untilMs = Infinity): string =>
  response.chunks.filter((c) => c.atMs <= untilMs).map((c) => c.text ?? '').join('');
