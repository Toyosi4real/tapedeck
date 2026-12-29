import { describeResilience, FAULT_NAMES, type Attempt, type FaultedCall, type FaultKind, type Resilience } from '../../client/src/faults.ts';
import type { Entry, FaultNote } from './api.ts';
import { ms } from './format.ts';

const times = (n: number): string => (n === 1 ? 'once' : n === 2 ? 'twice' : `${n} times`);

/** The few characters that stand for a fault: the status the app got, or what happened to the stream. */
const code = (kind: FaultKind | undefined, http: number): string => {
  if (kind === 'cut') return 'cut';
  if (kind === 'slow_start') return 'slow';
  if (kind === 'stall') return 'silent';
  return http ? String(http) : '...';
};

export const faultLabel = (entry: Entry): string => {
  const kind = entry.fault!.kind!;
  return `${kind === 'rate_limit' || kind === 'overloaded' || kind === 'server_error' ? `${entry.http || ''} ` : ''}${FAULT_NAMES[kind].toLowerCase()}`.trim();
};

/** What the app did after a fault, or how this attempt relates to the fault before it. */
export function whatNext(entry: Entry): string {
  const f = entry.fault as FaultNote;
  if (!f.kind) return `got through on attempt ${f.attempt}`;
  if (f.next === 'retried') return `retried after ${ms(f.nextAfterMs ?? 0)}`;
  if (f.next === 'gave_up') return 'the app gave up';
  if (f.next === 'waited') return 'the app waited it out';
  if (f.leftMs !== undefined) return `the app hung up after ${ms(f.leftMs)}`;
  return entry.status === 'running' ? 'in progress' : 'no retry yet';
}

function verdict(call: FaultedCall): string {
  const tries = call.attempts.length;
  const held = call.attempts.find((a) => a.fault)?.durationMs ?? 0;
  switch (call.outcome) {
    case 'recovered': return `The app retried ${times(tries - 1)}, waited ${ms(call.waitedMs)} in all and got its answer.`;
    case 'waited': return `The app stayed on the line for ${ms(held)} and got its answer.`;
    case 'gave_up': return `The app tried ${times(tries)} and then stopped. No answer reached it.`;
    default: return 'No retry yet. The run is still open.';
  }
}

const planOf = (run: Resilience): string => `${run.scenario ?? 'own rules'} · seed ${run.seed}`;

/** Every attempt at one call, in order, with the waits between them. */
export function Attempts({ run, call, current, onSelect }: { run: Resilience; call: FaultedCall; current: number; onSelect(key: string): void }) {
  const shown = call.attempts.find((a) => a.id === current);
  return (
    <section className="rehearsal" aria-label="Injected fault">
      <header>
        <p><strong>{shown?.fault ? `${FAULT_NAMES[shown.fault]} injected` : `${FAULT_NAMES[call.fault]} before this attempt`}</strong>{shown?.note ?? 'This attempt was let through.'}</p>
        <p>Call {call.call} of {run.tape}<br />{planOf(run)}</p>
      </header>
      <ol className="attempts">
        {call.attempts.map((a, i) => (
          <li key={a.id} className={a.waitedMs === undefined ? '' : 'after'}>
            {a.waitedMs !== undefined && <span className="gap">waited {ms(a.waitedMs)}</span>}
            <button className={a.fault ? 'bad' : 'good'} aria-current={a.id === current || undefined} onClick={() => onSelect(`call:${a.id}`)}>
              <b>{code(a.fault, a.http)}</b>
              <span>{a.fault ? FAULT_NAMES[a.fault] : 'Answered'}</span>
              <small>Attempt {i + 1}{a.leftMs === undefined ? '' : `, app left after ${ms(a.leftMs)}`}</small>
            </button>
          </li>
        ))}
        {call.outcome === 'gave_up' && <li className="after end"><span className="gap">no retry</span><i>Gave up</i></li>}
      </ol>
      <footer><span>{verdict(call)}</span><span>Nothing was sent to the provider</span></footer>
    </section>
  );
}

const state = (run: Resilience): { name: string; text: string } => {
  if (run.gaveUp > 0) return { name: 'gaveup', text: `Gave up on ${run.gaveUp}` };
  if (run.pending > 0) return { name: 'open', text: 'Waiting for a retry' };
  if (run.injected === 0) return { name: 'open', text: run.finished ? 'No faults fired' : 'Armed' };
  return { name: 'coped', text: 'Coped' };
};

const SHOWN = 6;

/** One card for each run that had faults: what was injected, and how the app coped. */
export function Rehearsals({ runs, onSelect, compact }: { runs: Resilience[]; onSelect(key: string): void; compact?: boolean }) {
  if (runs.length === 0) return compact ? <p className="none">Runs with faults appear here.</p> : null;
  return (
    <section className={compact ? 'runs compact' : 'runs'}>
      {!compact && <h3>Rehearsals</h3>}
      <p className="quiet">Faults injected into replays, and what your app did about them. None of this reached a provider or cost anything.</p>
      <ul>
        {runs.slice(0, compact ? runs.length : SHOWN).map((run) => {
          const s = state(run);
          return (
            <li key={run.run} className={s.name}>
              <header><strong>{run.tape}</strong><span>{planOf(run)}</span><em>{s.text}</em></header>
              <p>{describeResilience(run)}</p>
              {run.faulted.length > 0 && (
                <div className="marks">{run.faulted.map((call) => (
                  <span key={call.call}>
                    <small>Call {call.call}</small>
                    {call.attempts.map((a: Attempt, i) => <button key={a.id} className={a.fault ? 'bad' : 'good'} title={a.note ?? 'answered'} aria-label={`Call ${call.call}, attempt ${i + 1}: ${a.fault ? FAULT_NAMES[a.fault] : 'answered'}`} onClick={() => onSelect(`call:${a.id}`)}>{code(a.fault, a.http)}</button>)}
                    {call.outcome === 'gave_up' && <i>gave up</i>}
                  </span>
                ))}</div>
              )}
              <dl>
                <div><dt>Faults</dt><dd>{run.injected}</dd></div>
                <div><dt>Retries</dt><dd>{run.retries}</dd></div>
                <div><dt>Time waiting</dt><dd>{ms(run.waitedMs)}</dd></div>
                <div><dt>Recovered</dt><dd>{run.recovered + run.waited}<small> of {run.faulted.length}</small></dd></div>
              </dl>
            </li>
          );
        })}
      </ul>
      {!compact && runs.length > SHOWN && <p className="quiet">And {runs.length - SHOWN} earlier.</p>}
    </section>
  );
}
