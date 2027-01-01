import { useState } from 'react';
import type { Resilience } from '../../client/src/faults.ts';
import type { Entry, ProxyState } from './api.ts';
import { CopyButton } from './Copy.tsx';
import { Reels } from './Deck.tsx';
import { money, ms } from './format.ts';
import { headline, WELCOME } from './headline.ts';
import { Rehearsals } from './Rehearsal.tsx';

/** Columns on the display. Unused ones stay dark, as on a real machine. */
const SLOTS = 40;
const STEPS = 20;

const kindOf = (c: Entry): string => (c.fault?.kind ? 'fault' : c.status === 'blocked' || c.status === 'failed' ? 'stopped' : c.source);
const NAMES: Record<string, string> = { fault: 'fault injected', stopped: 'stopped', live: 'live', replay: 'replay' };

export function Overview({ calls, state, runs, onSelect }: { calls: Entry[]; state: ProxyState | null; runs: Resilience[]; onSelect(key: string): void }) {
  const [near, setNear] = useState<Entry | null>(null);
  if (calls.length === 0) return <Welcome mode={state?.mode ?? 'auto'} providers={state?.providers ?? []} />;
  // An attempt that got a fault is not an answer, so it is left out of what replays saved.
  const done = calls.filter((c) => c.status === 'done' && !c.fault?.kind);
  const injected = calls.filter((c) => c.fault?.kind).length;
  const replays = done.filter((c) => c.source === 'replay');
  const live = done.filter((c) => c.source === 'live');
  const saved = replays.reduce((n, c) => n + (c.costUsd ?? 0), 0);
  const time = live.length ? live.reduce((n, c) => n + c.durationMs, 0) / live.length : 0;
  const stopped = calls.filter((c) => !c.fault?.kind && (c.status === 'blocked' || c.status === 'failed')).length;
  const shown = calls.slice(0, SLOTS).reverse();
  const most = Math.max(...shown.map((c) => c.costUsd ?? 0), 1e-9);
  const focus = near ?? shown.at(-1)!;
  return (
    <div className="overview">
      <h2>{headline({ mode: state?.mode ?? 'auto', live: live.length, replays: replays.length, saved })}</h2>
      <p className="lead">{done.length === 0 ? 'Open one on the left to see what became of it.' : `${replays.length} of ${done.length} call${done.length === 1 ? '' : 's'} came from tape instead of the provider.`}</p>
      <section className="meterbridge">
        <header><p>{focus.model || focus.path}<span>{focus.status === 'running' ? 'running now' : focus.fault?.kind ? `fault injected: ${focus.fault.note ?? focus.fault.kind}` : focus.error ? focus.status : `${focus.source === 'live' ? 'paid' : 'saved'} ${focus.costUsd === null ? 'an unknown amount' : money(focus.costUsd)} in ${ms(focus.durationMs)}`}</span></p>
          <ul><li className="live">Live, paid</li><li className="replay">Replayed, free</li>{injected > 0 && <li className="fault">Fault injected</li>}{stopped > 0 && <li className="stopped">Stopped</li>}</ul></header>
        <div className="bars" onMouseLeave={() => setNear(null)}>{shown.map((c) => (
          <button key={c.id} className={`${kindOf(c)}${c.status === 'running' ? ' running' : ''}`} aria-label={`Call ${c.id}, ${c.model || c.path}, ${NAMES[kindOf(c)]}`} onMouseEnter={() => setNear(c)} onFocus={() => setNear(c)} onClick={() => onSelect(`call:${c.id}`)}><i style={{ height: `${(Math.max(1, Math.round(((c.costUsd ?? 0) / most) * STEPS)) / STEPS) * 100}%` }} /></button>
        ))}{Array.from({ length: SLOTS - shown.length }, (_, i) => <span key={i} />)}</div>
        <footer><span>Oldest of the last {SLOTS}</span><span>Taller means a more expensive call</span></footer>
      </section>
      <dl className="figures">
        <div><dt>Average live call</dt><dd>{time ? ms(time) : 'none yet'}</dd></div>
        <div><dt>Average replay</dt><dd>{replays.length ? ms(replays.reduce((n, c) => n + c.durationMs, 0) / replays.length) : 'none yet'}</dd></div>
        <div><dt>Paid for</dt><dd>{live.length}<small> call{live.length === 1 ? '' : 's'}</small></dd></div>
        <div><dt>Stopped</dt><dd>{stopped}<small> call{stopped === 1 ? '' : 's'}</small></dd></div>
      </dl>
      <Rehearsals runs={runs} onSelect={onSelect} />
      <Connect providers={state?.providers ?? []} />
    </div>
  );
}

const Welcome = ({ mode, providers }: { mode: string; providers: string[] }) => (
  <div className="overview first">
    <Reels progress={0.3} at={0} />
    <h2>{(WELCOME[mode] ?? WELCOME.auto)!.title}</h2>
    <p className="lead">{(WELCOME[mode] ?? WELCOME.auto)!.text}</p>
    <Connect providers={providers} />
  </div>
);

const BUILT_IN = ['anthropic', 'openai'];

function Connect({ providers }: { providers: string[] }) {
  // Only the two libraries have a variable for it. Others are given the address in their settings.
  const others = providers.filter((p) => !BUILT_IN.includes(p));
  const lines = [['ANTHROPIC_BASE_URL', `${location.origin}/anthropic`], ['OPENAI_BASE_URL', `${location.origin}/openai/v1`]] as const;
  return (
    <section className="connect">
      <h3>Connect an app</h3>
      {lines.map(([name, url]) => (
        <div key={name}><code><b>{name}</b>={url}</code><CopyButton text={`${name}=${url}`} label="Copy" of={name} /></div>
      ))}
      {others.map((name) => (
        <div key={name}><code><b>{name}</b> {location.origin}/{name}</code><CopyButton text={`${location.origin}/${name}`} label="Copy" of={`the address of ${name}`} /></div>
      ))}
    </section>
  );
}
