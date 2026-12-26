import { useState } from 'react';
import type { Call } from '../../client/src/tape.ts';
import { api, useCalls, useLoaded, type Entry, type ProxyState, type Recording } from './api.ts';
import { Compare } from './Compare.tsx';
import { Detail } from './Detail.tsx';
import { money, ms } from './format.ts';

const fromTape = (call: Call, title: string): Recording => ({ title, model: call.model ?? '', request: call.request, response: call.response, usage: call.usage ?? null, costUsd: call.costUsd ?? null, error: null });

export function App() {
  const { calls, connected } = useCalls();
  const [view, setView] = useState<'calls' | 'tapes'>('calls');
  const [selected, setSelected] = useState<string | null>(null);
  const [tape, setTape] = useState<string | null>(null);
  const [pinned, setPinned] = useState<Recording | null>(null);
  const finished = calls.filter((c) => c.status !== 'running').length;
  const { data: state } = useLoaded(`${finished}:${connected}`, api.state);

  const entry = calls.find((c) => `call:${c.id}` === selected);
  const { data: loaded, error } = useLoaded(`${selected}:${entry?.status}`, async (): Promise<{ key: string; recording: Recording } | null> => {
    if (!selected) return null;
    if (selected.startsWith('call:')) return { key: selected, recording: await api.call(Number(selected.slice(5))) };
    const [, name, index] = /^tape:(.*):(\d+)$/.exec(selected)!;
    const call = (await api.tape(name!)).calls[Number(index)];
    if (!call) throw new Error('That recording is no longer on the tape');
    return { key: selected, recording: fromTape(call, `${name}, call ${Number(index) + 1}`) };
  });
  const recording = loaded?.key === selected ? loaded?.recording : null;

  return (
    <div className={selected ? 'app open' : 'app'}>
      <header className="top">
        <h1><Reels />Tapedeck</h1>
        <nav className="switch" aria-label="View">
          {(['calls', 'tapes'] as const).map((v) => <button key={v} aria-pressed={view === v} onClick={() => setView(v)}>{v === 'calls' ? 'Calls' : 'Tapes'}</button>)}
        </nav>
        {state && <Meter state={state} calls={calls} />}
      </header>
      {!connected && <p className="banner" role="status">Tapedeck has stopped or is restarting. Trying to reconnect...</p>}
      <div className="list">
        {view === 'calls' ? <Calls calls={calls} state={state} selected={selected} onSelect={setSelected} /> : <Tapes open={tape} refresh={finished} onOpen={setTape} selected={selected} onSelect={setSelected} />}
      </div>
      <main className="detail">
        {selected && <button className="back" onClick={() => setSelected(null)}>Back to list</button>}
        {error && selected && <p className="error pad" role="alert">{error}</p>}
        {!selected && <p className="empty">Choose a call to read its conversation and play back its stream.</p>}
        {recording && pinned && pinned !== recording
          ? <Compare before={pinned} after={recording} onClose={() => setPinned(null)} />
          : recording && <Detail key={selected} recording={recording} running={entry?.status === 'running'} pinned={pinned === recording} onPin={() => setPinned(pinned === recording ? null : recording)} />}
      </main>
    </div>
  );
}

function Meter({ state, calls }: { state: ProxyState; calls: Entry[] }) {
  const { limitUsd, spentUsd, reservedUsd } = state.budget;
  const saved = calls.reduce((sum, c) => sum + (c.source === 'replay' && c.status === 'done' ? c.costUsd ?? 0 : 0), 0);
  return (
    <dl className="meter">
      <div><dt>Spent</dt><dd>{money(spentUsd)}{limitUsd > 0 && <> of {money(limitUsd)}</>}</dd>
        {limitUsd > 0 && <div className="bar" role="img" aria-label={`${Math.round((spentUsd / limitUsd) * 100)}% of the limit spent`}><i style={{ width: `${Math.min(100, (spentUsd / limitUsd) * 100)}%` }} /><i className="held" style={{ width: `${Math.min(100, (reservedUsd / limitUsd) * 100)}%` }} /></div>}
      </div>
      <div><dt>Saved by replays</dt><dd>{money(saved)}</dd></div>
    </dl>
  );
}

function Calls({ calls, state, selected, onSelect }: { calls: Entry[]; state: ProxyState | null; selected: string | null; onSelect(key: string): void }) {
  if (calls.length === 0) {
    return (
      <div className="welcome">
        <h2>Waiting for the first call</h2>
        <p>Point your app at Tapedeck, then use it as normal. It runs in <strong>{state?.mode ?? 'auto'}</strong> mode.</p>
        <pre>{`ANTHROPIC_BASE_URL=${location.origin}/anthropic\nOPENAI_BASE_URL=${location.origin}/openai/v1`}</pre>
      </div>
    );
  }
  return (
    <ul className="rows">
      {calls.map((c) => (
        <li key={c.id}>
          <button className="row" aria-current={selected === `call:${c.id}` || undefined} onClick={() => onSelect(`call:${c.id}`)}>
            <Badge entry={c} />
            <span className="name">{c.model || c.path}</span>
            <span className="num">{c.status === 'running' ? 'running' : c.status === 'done' ? ms(c.durationMs) : ''}</span>
            <span className="sub">{c.error ?? c.tape}</span>
            <span className="num sub">{c.costUsd !== null && (c.source === 'replay' ? <s aria-label={`saved ${money(c.costUsd)}`}>{money(c.costUsd)}</s> : money(c.costUsd))}</span>
          </button>
        </li>
      ))}
    </ul>
  );
}

function Badge({ entry }: { entry: Entry }) {
  if (entry.status === 'blocked' || entry.status === 'failed') return <span className="badge bad">{entry.status}</span>;
  return <span className={`badge ${entry.source}`}>{entry.source}{entry.http >= 400 ? ` ${entry.http}` : ''}</span>;
}

function Tapes({ open, refresh, onOpen, selected, onSelect }: { open: string | null; refresh: number; onOpen(name: string | null): void; selected: string | null; onSelect(key: string): void }) {
  const { data: tapes, error } = useLoaded(`${refresh}`, api.tapes);
  const { data: tape } = useLoaded(`${open}:${refresh}`, async () => (open ? { name: open, ...(await api.tape(open)) } : null));
  if (error) return <p className="error pad">{error}</p>;
  if (tapes?.length === 0) return <div className="welcome"><h2>No tapes yet</h2><p>Calls are saved here once they finish.</p></div>;
  return (
    <ul className="rows">
      {tapes?.map((t) => (
        <li key={t.name}>
          <button className="row tape" aria-expanded={open === t.name} disabled={!!t.error} onClick={() => onOpen(open === t.name ? null : t.name)}>
            <span className="name">{t.name}</span><span className="num">{t.calls} call{t.calls === 1 ? '' : 's'}</span>
            {t.error && <span className="sub error">{t.error}</span>}
          </button>
          {open === t.name && tape?.name === t.name && (
            <ul>{tape.calls.map((c, i) => (
              <li key={i}><button className="row nested" aria-current={selected === `tape:${t.name}:${i}` || undefined} onClick={() => onSelect(`tape:${t.name}:${i}`)}>
                <span className="name">{i + 1}. {c.model ?? c.request.path}</span><span className="num">{c.costUsd !== undefined && money(c.costUsd)}</span>
              </button></li>
            ))}</ul>
          )}
        </li>
      ))}
    </ul>
  );
}

const Reels = () => <svg viewBox="0 0 24 24" aria-hidden="true" fill="none" stroke="currentColor" strokeWidth="2.4"><circle cx="7" cy="12" r="4.5" /><circle cx="17" cy="12" r="4.5" /><path d="M7 16.5h10" /></svg>;
