import { useEffect, useState } from 'react';
import type { Call } from '../../client/src/tape.ts';
import { api, useCalls, useLoaded, type Entry, type ProxyState, type Recording } from './api.ts';
import { Compare } from './Compare.tsx';
import { Detail } from './Detail.tsx';
import { Overview } from './Overview.tsx';
import { faultLabel, Rehearsals, whatNext } from './Rehearsal.tsx';
import { money, ms } from './format.ts';

const fromTape = (call: Call, tape: string, title: string): Recording => ({ title, model: call.model ?? '', provider: call.provider, tape, at: call.at, firstMs: call.response.chunks[0]?.atMs, durationMs: call.response.chunks.at(-1)?.atMs, request: call.request, response: call.response, usage: call.usage ?? null, costUsd: call.costUsd ?? null, error: null });

/** What the address says is open, as in #call:12 or #tape:support-bot:0. */
const fromAddress = (): string | null => /^#((?:call|tape:[\w./-]+):\d+)$/.exec(location.hash)?.[1] ?? null;
const tapeOf = (selected: string | null): string | null => /^tape:(.*):\d+$/.exec(selected ?? '')?.[1] ?? null;

export function App() {
  const { calls, connected } = useCalls();
  const [selected, show] = useState(fromAddress);
  const [view, setView] = useState<'calls' | 'tapes' | 'runs'>(tapeOf(selected) ? 'tapes' : 'calls');
  const [tape, setTape] = useState(tapeOf(selected));
  // The open call is in the address, so it survives a reload and the Back button returns to it.
  const setSelected = (key: string | null): void => {
    if (key !== selected) history.pushState(null, '', key ? `#${key}` : location.pathname);
    show(key);
  };
  useEffect(() => {
    const follow = (): void => {
      const key = fromAddress();
      show(key);
      if (tapeOf(key)) { setView('tapes'); setTape(tapeOf(key)); }
    };
    window.addEventListener('popstate', follow);
    return () => window.removeEventListener('popstate', follow);
  }, []);
  const [pinned, setPinned] = useState<Recording | null>(null);
  const finished = calls.filter((c) => c.status !== 'running').length;
  // Asked again when a call starts too, because that is when its worst case is set aside.
  const { data: state } = useLoaded(`${calls[0]?.id}:${finished}:${connected}`, api.state);
  // A run can end without any call changing, so an open one is asked about again now and then.
  const [tick, setTick] = useState(0);
  const faults = calls.filter((c) => c.fault).map((c) => `${c.id}${c.status}${c.fault!.next ?? ''}`).join();
  const { data: runs } = useLoaded(`${faults}:${connected}:${tick}`, api.rehearsals);
  const waiting = runs?.some((r) => !r.finished && r.calls > 0) ?? false;
  useEffect(() => {
    if (!waiting) return;
    const timer = setInterval(() => setTick((n) => n + 1), 3000);
    return () => clearInterval(timer);
  }, [waiting]);

  // Escape leaves a comparison first, then the open call, and puts the keyboard back on its row.
  useEffect(() => {
    if (!selected) return;
    const leave = (e: KeyboardEvent): void => {
      if (e.key !== 'Escape' || e.defaultPrevented) return;
      if (pinned) { setPinned(null); return; }
      setSelected(null);
      requestAnimationFrame(() => document.querySelector<HTMLElement>(`[data-key="${CSS.escape(selected)}"]`)?.focus());
    };
    window.addEventListener('keydown', leave);
    return () => window.removeEventListener('keydown', leave);
  }, [selected, pinned]);

  const entry = calls.find((c) => `call:${c.id}` === selected);
  const { data: loaded, error } = useLoaded(`${selected}:${entry?.status}`, async (): Promise<{ key: string; recording: Recording } | null> => {
    if (!selected) return null;
    if (selected.startsWith('call:')) return { key: selected, recording: await api.call(Number(selected.slice(5))) };
    const [, name, index] = /^tape:(.*):(\d+)$/.exec(selected)!;
    const call = (await api.tape(name!)).calls[Number(index)];
    if (!call) throw new Error('That recording is no longer on the tape');
    return { key: selected, recording: fromTape(call, name!, `${name}, call ${Number(index) + 1}`) };
  });
  const recording = loaded?.key === selected ? loaded?.recording : null;
  // By what it is, not by identity: a call that is opened again is loaded again, and must not be compared with itself.
  const isPinned = !!pinned && pinned.title === recording?.title && pinned.at === recording.at;
  // Names the tab, and the entries in the list behind the Back button.
  const heading = !recording ? '' : pinned && !isPinned ? `${pinned.title} and ${recording.title}` : recording.title;
  useEffect(() => { document.title = heading ? `${heading} - Tapedeck` : 'Tapedeck'; }, [heading]);

  return (
    <div className={selected ? 'app open' : 'app'}>
      <header className="top">
        <h1><button onClick={() => setSelected(null)}><Logo />Tapedeck</button></h1>
        {state && <p className={`mode ${state.mode}`}>{{ auto: 'Auto', replay: 'Replay only', record: 'Recording', pass: 'Pass through' }[state.mode] ?? state.mode}</p>}
        {state && <Meter state={state} />}
      </header>
      {!connected && <p className="banner" role="status">Tapedeck has stopped or is restarting. Trying to reconnect...</p>}
      <div className="list">
        <nav className="switch" aria-label="View">
          {(['calls', 'tapes', 'runs'] as const).filter((v) => v !== 'runs' || runs?.length).map((v) => <button key={v} aria-pressed={view === v} onClick={() => setView(v)}>{{ calls: 'Calls', tapes: 'Tapes', runs: 'Rehearsals' }[v]}</button>)}
        </nav>
        {view === 'calls' && <Calls calls={calls} selected={selected} onSelect={setSelected} />}
        {view === 'tapes' && <Tapes open={tape} refresh={finished} onOpen={setTape} selected={selected} onSelect={setSelected} />}
        {view === 'runs' && <Rehearsals runs={runs ?? []} onSelect={setSelected} compact />}
      </div>
      <main className="detail">
        {selected && <button className="back" onClick={() => setSelected(null)}>Back to list</button>}
        {error && selected && <p className="error pad" role="alert">{error}</p>}
        {!selected && <Overview calls={calls} state={state} runs={runs ?? []} onSelect={setSelected} />}
        {recording && pinned && !isPinned
          ? <Compare before={pinned} after={recording} onClose={() => setPinned(null)} />
          : recording && <Detail key={selected} recording={recording} running={entry?.status === 'running'} pinned={isPinned} onPin={() => setPinned(isPinned ? null : recording)} runs={runs ?? []} onSelect={setSelected} />}
      </main>
    </div>
  );
}

const LIGHTS = 28;

/** A row of lights, like the level meter of a tape machine. */
function Meter({ state }: { state: ProxyState }) {
  const { limitUsd, spentUsd, reservedUsd } = state.budget;
  const lit = Math.ceil((spentUsd / limitUsd) * LIGHTS);
  const held = Math.ceil(((spentUsd + reservedUsd) / limitUsd) * LIGHTS);
  return (
    <div className="meter">
      <p>Spent <strong>{money(spentUsd)}</strong>{limitUsd > 0 && <> of {money(limitUsd)}</>}</p>
      {limitUsd > 0 && <div role="img" aria-label={`${Math.round((spentUsd / limitUsd) * 100)}% of the limit spent`}>{Array.from({ length: LIGHTS }, (_, i) => <i key={i} className={i < lit ? 'lit' : i < held ? 'held' : ''} />)}</div>}
    </div>
  );
}

/** The field above a list. Escape empties it before it does anything else. */
function Find({ label, hint, query, onQuery, count }: { label: string; hint: string; query: string; onQuery(query: string): void; count: string }) {
  return (
    <div className="find">
      <input type="search" value={query} onChange={(e) => onQuery(e.target.value)} onKeyDown={(e) => { if (e.key === 'Escape' && query) { e.stopPropagation(); onQuery(''); } }} placeholder={hint} aria-label={label} />
      {query.trim() && <p role="status">{count}</p>}
    </div>
  );
}

const wordsOf = (query: string): string[] => query.toLowerCase().split(/\s+/).filter(Boolean);

function Calls({ calls, selected, onSelect }: { calls: Entry[]; selected: string | null; onSelect(key: string): void }) {
  const [query, setQuery] = useState('');
  if (calls.length === 0) return <p className="none">Calls appear here as your app makes them.</p>;
  // Every word has to be somewhere in what the row shows, so "replay opus" finds replays of that model.
  const words = wordsOf(query);
  const shown = words.length === 0 ? calls : calls.filter((c) => {
    const text = [c.model, c.path, c.tape, c.provider, c.source, c.status, c.http || '', c.error ?? '', c.fault ? `fault ${c.fault.kind ? faultLabel(c) : ''} ${whatNext(c)}` : ''].join(' ').toLowerCase();
    return words.every((w) => text.includes(w));
  });
  return (
    <>
      <Find label="Find calls" hint="Find by model, tape or status" query={query} onQuery={setQuery} count={`${shown.length} of ${calls.length}`} />
      {shown.length === 0 && <p className="none">No call matches. Try a model, a tape, or a word such as replay, live, blocked or fault.</p>}
      <ul className="rows">
        {shown.map((c) => (
          <li key={c.id}>
            <button className={`row ${c.source}`} data-key={`call:${c.id}`} aria-current={selected === `call:${c.id}` || undefined} onClick={() => onSelect(`call:${c.id}`)}>
              <span className="name">{c.model || c.path}</span>
              <span className="num">{c.costUsd !== null && (c.source === 'replay' ? <s aria-label={`saved ${money(c.costUsd)}`}>{money(c.costUsd)}</s> : money(c.costUsd))}</span>
              <span className="sub" title={c.tape}><Badge entry={c} />{c.fault ? whatNext(c) : c.error ?? c.tape}</span>
              <span className="num sub">{c.status === 'running' ? 'running' : c.status === 'done' ? ms(c.durationMs) : ''}</span>
            </button>
          </li>
        ))}
      </ul>
    </>
  );
}

function Badge({ entry }: { entry: Entry }) {
  if (entry.fault?.kind) return <span className="badge fault">{faultLabel(entry)}</span>;
  if (entry.status === 'blocked' || entry.status === 'failed') return <span className="badge bad">{entry.status}</span>;
  return <span className={`badge ${entry.source}`}>{entry.source}{entry.http >= 400 ? ` ${entry.http}` : ''}</span>;
}

/** So few can be seen at a glance. With a tape for each test there are soon hundreds. */
const FEW_TAPES = 8;

function Tapes({ open, refresh, onOpen, selected, onSelect }: { open: string | null; refresh: number; onOpen(name: string | null): void; selected: string | null; onSelect(key: string): void }) {
  const { data: tapes, error } = useLoaded(`${refresh}`, api.tapes);
  const { data: tape } = useLoaded(`${open}:${refresh}`, async () => (open ? { name: open, ...(await api.tape(open)) } : null));
  const [query, setQuery] = useState('');
  if (error) return <p className="error pad">{error}</p>;
  if (tapes?.length === 0) return <p className="none">No tapes yet. Calls are saved here once they finish.</p>;
  const many = !!tapes && tapes.length > FEW_TAPES;
  const words = many ? wordsOf(query) : [];
  const shown = tapes?.filter((t) => words.every((w) => `${t.name} ${t.error ?? ''}`.toLowerCase().includes(w)));
  return (
    <>
      {many && <Find label="Find tapes" hint="Find by name" query={query} onQuery={setQuery} count={`${shown!.length} of ${tapes!.length}`} />}
      {shown?.length === 0 && <p className="none">No tape has a name like that.</p>}
      <ul className="rows">
        {shown?.map((t) => (
          <li key={t.name}>
            <button className="row tape" aria-expanded={open === t.name} disabled={!!t.error} onClick={() => onOpen(open === t.name ? null : t.name)}>
              <span className="name" title={t.name}>{t.name.slice(t.name.lastIndexOf('/') + 1)}</span><span className="num">{t.calls} call{t.calls === 1 ? '' : 's'}</span>
            {/* On a line of its own: in front, the folder would push the name of the test out of sight. */}
            {t.name.includes('/') && <span className="sub">{t.name.slice(0, t.name.lastIndexOf('/'))}</span>}
              {t.error && <span className="sub error">{t.error}</span>}
            </button>
            {open === t.name && tape?.name === t.name && (
              <ul>{tape.calls.map((c, i) => (
                <li key={i}><button className="row nested" data-key={`tape:${t.name}:${i}`} aria-current={selected === `tape:${t.name}:${i}` || undefined} onClick={() => onSelect(`tape:${t.name}:${i}`)}>
                  <span className="name">{i + 1}. {c.model ?? c.request.path}</span><span className="num">{c.costUsd !== undefined && money(c.costUsd)}</span>
                </button></li>
              ))}</ul>
            )}
          </li>
        ))}
      </ul>
    </>
  );
}

const Logo = () => <svg viewBox="0 0 24 24" aria-hidden="true" fill="none" stroke="currentColor" strokeWidth="2.4"><circle cx="7" cy="12" r="4.5" /><circle cx="17" cy="12" r="4.5" /><path d="M7 16.5h10" /></svg>;
