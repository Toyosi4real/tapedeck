/** Faults a replay can be given, and the report of how the app coped. Keep in step with proxy/internal/fault. */

/** How a provider lets an app down. */
export type FaultKind = 'rate_limit' | 'overloaded' | 'server_error' | 'slow_start' | 'stall' | 'cut';

/**
 * rate-limit: the first call gets 429 twice. overloaded: the first call gets 529 (503 from OpenAI) twice.
 * outage: every call gets 500, every time. slow-start: the first byte of the first call is held back.
 * stalled-stream: the first call goes silent part way. cut-stream: the first call breaks off part way.
 * bad-day: about half the calls get one of the above, chosen by the seed.
 */
export type Scenario = 'rate-limit' | 'overloaded' | 'outage' | 'slow-start' | 'stalled-stream' | 'cut-stream' | 'bad-day';
export const SCENARIOS: readonly Scenario[] = ['rate-limit', 'overloaded', 'outage', 'slow-start', 'stalled-stream', 'cut-stream', 'bad-day'];

export interface FaultRule {
  /** Which call of the session, counted from 1. Retries of a call are not counted. Default: every call. */
  call?: number | 'all';
  fault: FaultKind;
  /** How many attempts fail before the call gets through. Default: 1. */
  times?: number | 'always';
  /** Seconds a rate limit tells the app to wait. Default: 1. */
  retryAfter?: number;
  /** How long a slow start or a silence lasts. Default: 2000. */
  delayMs?: number;
  /** Pieces of the response sent before a silence or a cut. Default: chosen by the seed. */
  after?: number;
}

export interface FaultPlan {
  scenario?: Scenario;
  /** The same seed always gives the same faults. Default: `$TAPEDECK_SEED`, then one chosen and reported by the proxy. */
  seed?: number;
  /** Rules come before the scenario, so they can change single calls of it. */
  rules?: FaultRule[];
  /** For every rate limit that does not set its own. */
  retryAfter?: number;
  /** For every slow start and silence that does not set its own. */
  delayMs?: number;
}

/** The name of a scenario, or a plan. */
export type Faults = Scenario | FaultPlan;

export interface Attempt {
  /** The number of the call in the dashboard. */
  id: number;
  /** Missing on the attempt that was let through. */
  fault?: FaultKind;
  note?: string;
  http: number;
  /** When the attempt started, counted from the start of the first one. */
  atMs: number;
  durationMs: number;
  /** How long the app waited after the attempt before. */
  waitedMs?: number;
  /** How long the app stayed before it hung up. */
  leftMs?: number;
}

export interface FaultedCall {
  call: number;
  fault: FaultKind;
  /** recovered: a later attempt got the answer. waited: the app sat through the delay. gave_up: no answer. pending: the run is not over. */
  outcome: 'recovered' | 'waited' | 'gave_up' | 'pending';
  waitedMs: number;
  attempts: Attempt[];
}

/** How an app coped with the faults of one run. */
export interface Resilience {
  run: string;
  tape: string;
  scenario?: Scenario;
  seed: number;
  finished: boolean;
  /** Calls answered from tape, retries not counted. */
  calls: number;
  /** Attempts that got a fault. */
  injected: number;
  recovered: number;
  waited: number;
  gaveUp: number;
  pending: number;
  retries: number;
  waitedMs: number;
  faulted: FaultedCall[];
}

export const FAULT_NAMES: Record<FaultKind, string> = { rate_limit: 'Rate limit', overloaded: 'Overloaded', server_error: 'Server error', slow_start: 'Slow start', stall: 'Silent stream', cut: 'Cut stream' };

/** The plan to send to the proxy. A seed in `$TAPEDECK_SEED` is used when the test did not choose one. */
export function faultPlan(faults: Faults, env: NodeJS.ProcessEnv = process.env): FaultPlan {
  const plan: FaultPlan = typeof faults === 'string' ? { scenario: faults } : { ...faults };
  if (plan.seed === undefined && env.TAPEDECK_SEED) {
    const seed = Number(env.TAPEDECK_SEED);
    if (!Number.isSafeInteger(seed) || seed < 0) throw new Error(`TAPEDECK_SEED is "${env.TAPEDECK_SEED}". Use a whole number from 0 up.`);
    plan.seed = seed;
  }
  return plan;
}

const many = (n: number, one: string, more = `${one}s`): string => `${n} ${n === 1 ? one : more}`;
const time = (ms: number): string => (Math.round(ms) < 1000 ? `${Math.round(ms)} ms` : `${(ms / 1000).toFixed(1)} s`);

/** A run in a sentence or two, as shown in the dashboard. */
export function describeResilience(r: Resilience): string {
  if (r.injected === 0) return r.calls === 0 ? 'No calls were replayed, so no faults were injected.' : `No faults were injected into the ${many(r.calls, 'replayed call')}.`;
  const parts = [`${many(r.injected, 'fault')} injected into ${r.faulted.length} of ${many(r.calls, 'call')}.`];
  if (r.recovered) parts.push(`The app recovered ${r.recovered === r.faulted.length ? (r.recovered === 1 ? 'it' : 'them all') : many(r.recovered, 'call')} with ${many(r.retries, 'retry', 'retries')} and ${time(r.waitedMs)} of waiting.`);
  if (r.waited) parts.push(`It sat through ${many(r.waited, 'slow response')}.`);
  if (r.gaveUp) parts.push(`It gave up on ${many(r.gaveUp, 'call')}.`);
  if (r.pending) parts.push(`${many(r.pending, 'call has', 'calls have')} no answer yet.`);
  return parts.join(' ');
}

/** What to tell someone whose test failed, so the same faults can be had again. */
export const repeatHint = (faults: { scenario?: string; seed: number }): string =>
  `Tapedeck injected faults${faults.scenario ? ` (${faults.scenario})` : ''} with seed ${faults.seed}. Set TAPEDECK_SEED=${faults.seed} to get the same ones again.`;
