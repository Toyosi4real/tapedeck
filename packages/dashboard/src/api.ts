import { useEffect, useState } from 'react';
import type { FaultKind, Resilience } from '../../client/src/faults.ts';
import type { Tape, TapeRequest, TapeResponse, Usage } from '../../client/src/tape.ts';

/** On a call that had a fault injected, or that was the retry of one. Keep in step with proxy/internal/server/rehearsal.go. */
export interface FaultNote { call: number; attempt: number; kind?: FaultKind; note?: string; waitedMs?: number; leftMs?: number; next?: 'retried' | 'waited' | 'gave_up'; nextAfterMs?: number }

export interface Entry {
  id: number;
  at: string;
  tape: string;
  provider: string;
  path: string;
  model: string;
  source: 'live' | 'replay';
  status: 'running' | 'done' | 'failed' | 'blocked';
  http: number;
  firstMs: number;
  durationMs: number;
  usage: Usage | null;
  costUsd: number | null;
  error?: string;
  fault?: FaultNote;
}
export interface TapeInfo { name: string; calls: number; error?: string }
export interface ProxyState { mode: string; tape: string; budget: { limitUsd: number; spentUsd: number; reservedUsd: number }; providers: string[] }

/** One call, whether it comes from the live list or from a tape. */
export interface Recording {
  /** The number of the call in the list. Recordings read from a tape have none. */
  id?: number;
  title: string;
  model: string;
  provider: string;
  /** Where the answer came from. Recordings read from a tape have none: they are the tape. */
  source?: 'live' | 'replay';
  status?: Entry['status'];
  tape: string;
  /** When the call was made, or for a recording on a tape, when it was recorded. */
  at: string;
  /** How long the first piece and the whole answer took. Missing while the call runs. */
  firstMs?: number;
  durationMs?: number;
  request: TapeRequest;
  response: TapeResponse;
  usage: Usage | null;
  costUsd: number | null;
  error: string | null;
}

async function get<T>(url: string): Promise<T> {
  const response = await fetch(`/_tapedeck/${url}`).catch(() => { throw new Error('Tapedeck is not answering. Check that it is still running.'); });
  const data = await response.json() as T & { error?: { message: string } };
  if (!response.ok) throw new Error(data.error?.message ?? 'Something went wrong');
  return data;
}

export const api = {
  state: () => get<ProxyState>('state'),
  tapes: () => get<TapeInfo[]>('tapes'),
  rehearsals: () => get<Resilience[]>('rehearsals'),
  tape: (name: string) => get<Tape>(`tapes/${name.split('/').map(encodeURIComponent).join('/')}`),
  call: async (id: number): Promise<Recording> => {
    const d = await get<Entry & { request: TapeRequest; response: TapeResponse }>(`calls/${id}`);
    const timing = d.status === 'running' || d.status === 'blocked' ? {} : { firstMs: d.response.chunks.length ? d.firstMs : undefined, durationMs: d.durationMs };
    return { id, title: `Call ${id}`, model: d.model, provider: d.provider, source: d.source, status: d.status, tape: d.tape, at: d.at, ...timing, request: d.request, response: d.response, usage: d.usage, costUsd: d.costUsd, error: d.error ?? null };
  },
};

/** As many as the proxy keeps. An older row could no longer be opened. Keep in step with keepEntries in proxy/internal/server/events.go. */
const KEPT = 500;

/** Adds a call, or replaces what was known of it. */
export function withCall(old: Map<number, Entry>, call: Entry): Map<number, Entry> {
  const calls = new Map(old).set(call.id, call);
  for (const id of [...calls.keys()].sort((a, b) => a - b).slice(0, Math.max(0, calls.size - KEPT))) calls.delete(id);
  return calls;
}

/** The last calls since the proxy started, newest first, kept up to date. */
export function useCalls(): { calls: Entry[]; connected: boolean } {
  const [calls, setCalls] = useState<Map<number, Entry>>(new Map());
  const [connected, setConnected] = useState(true);
  useEffect(() => {
    const source = new EventSource('/_tapedeck/events');
    // Every connection starts with the full list, so nothing is missed after a break.
    source.addEventListener('past', (e) => {
      setConnected(true);
      setCalls(new Map((JSON.parse((e as MessageEvent<string>).data) as Entry[]).map((c) => [c.id, c])));
    });
    source.onmessage = (e: MessageEvent<string>) => {
      const call = JSON.parse(e.data) as Entry;
      setCalls((old) => withCall(old, call));
    };
    source.onerror = () => setConnected(false);
    return () => source.close();
  }, []);
  return { calls: [...calls.values()].sort((a, b) => b.id - a.id), connected };
}

/** Loads again whenever `key` changes. The previous data stays visible until the new data is here. */
export function useLoaded<T>(key: string, load: () => Promise<T>): { data: T | null; error: string | null } {
  const [result, setResult] = useState<{ data: T | null; error: string | null }>({ data: null, error: null });
  useEffect(() => {
    let current = true;
    load().then((data) => current && setResult({ data, error: null }), (e: Error) => current && setResult({ data: null, error: e.message }));
    return () => { current = false; };
  }, [key]);
  return result;
}
