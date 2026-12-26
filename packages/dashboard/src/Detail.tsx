import { useEffect, useMemo, useState } from 'react';
import { readRequest, readResponse, type Part, type Turn } from '../../client/src/transcript.ts';
import type { Recording } from './api.ts';
import { count, money, ms } from './format.ts';

export function Detail({ recording, running, pinned, onPin }: { recording: Recording; running: boolean; pinned: boolean; onPin(): void }) {
  const { request, response, usage, costUsd } = recording;
  const end = response.chunks.at(-1)?.atMs ?? 0;
  const [at, setAt] = useState<number | null>(null); // null shows the whole response
  const [playing, setPlaying] = useState(false);
  const [raw, setRaw] = useState(false);
  const conversation = useMemo(() => readRequest(request), [request]);
  const answer = useMemo(() => readResponse(response, at ?? Infinity), [response, at]);

  useEffect(() => {
    if (!playing) return;
    const started = performance.now() - (at ?? 0);
    let frame = requestAnimationFrame(function step(now) {
      const t = now - started;
      if (t >= end) { setAt(null); setPlaying(false); return; }
      setAt(t);
      frame = requestAnimationFrame(step);
    });
    return () => cancelAnimationFrame(frame);
  }, [playing, end]);

  const play = (): void => {
    if (!playing && at === null) setAt(0);
    setPlaying(!playing);
  };
  return (
    <article>
      <header className="head">
        <h2>{recording.title}</h2>
        <button onClick={onPin} aria-pressed={pinned}>{pinned ? 'Now choose another call' : 'Compare with...'}</button>
        <dl className="facts">
          <div><dt>Model</dt><dd>{recording.model || 'not given'}</dd></div>
          {usage && <div><dt>Tokens in</dt><dd>{count(usage.input + (usage.cacheRead ?? 0) + (usage.cacheWrite5m ?? 0) + (usage.cacheWrite1h ?? 0))}{usage.cacheRead ? ` (${count(usage.cacheRead)} from cache)` : ''}</dd></div>}
          {usage && <div><dt>Tokens out</dt><dd>{count(usage.output)}</dd></div>}
          <div><dt>Cost</dt><dd>{costUsd === null ? 'unknown' : money(costUsd)}</dd></div>
          {answer.stopReason && at === null && <div><dt>Stopped because</dt><dd>{answer.stopReason.replaceAll('_', ' ')}</dd></div>}
        </dl>
        {recording.error && <p className="error pre">{recording.error}</p>}
      </header>

      {response.chunks.length > 1 && (
        <section className="track" aria-label="Stream playback">
          <button className="play" onClick={play}>{playing ? 'Pause' : 'Play'}</button>
          <Track times={response.chunks.map((c) => c.atMs)} end={end} at={at} onSeek={(t) => { setPlaying(false); setAt(t); }} />
          <span className="num">{ms(at ?? end)}</span>
        </section>
      )}

      <div className="transcript">
        {conversation.system && <TurnView turn={{ role: 'system', parts: [{ kind: 'text', text: conversation.system }] }} />}
        {conversation.turns.map((t, i) => <TurnView key={i} turn={t} />)}
        {answer.turn.parts.length > 0 && <TurnView turn={answer.turn} fresh />}
        {answer.error && <p className="error pre">{answer.error}</p>}
        {running && <p className="quiet">The answer appears here when the call finishes.</p>}
        {!running && response.chunks.length === 0 && !recording.error && <p className="quiet">The response was empty.</p>}
      </div>

      <section className="more">
        {conversation.tools.length > 0 && <p><strong>Tools offered</strong> {conversation.tools.join(', ')}</p>}
        <button onClick={() => setRaw(!raw)} aria-expanded={raw}>{raw ? 'Hide raw data' : 'Show raw data'}</button>
        {raw && <><h3>{request.method} {request.path}</h3><pre>{JSON.stringify(request.body ?? null, null, 2)}</pre><h3>Response, HTTP {response.status}</h3><pre>{response.chunks.map((c) => c.text ?? `(${c.base64?.length ?? 0} characters of binary data)`).join('')}</pre></>}
      </section>
    </article>
  );
}

/** One mark for each piece of the stream, placed when it arrived, so pauses can be seen. */
function Track({ times, end, at, onSeek }: { times: number[]; end: number; at: number | null; onSeek(ms: number): void }) {
  const x = (t: number): number => (end === 0 ? 0 : (t / end) * 100);
  const now = at ?? end;
  return (
    <div className="ticks">
      <svg viewBox="0 0 100 20" preserveAspectRatio="none" aria-hidden="true">
        {times.map((t, i) => <line key={i} x1={x(t)} x2={x(t)} y1="3" y2="17" className={t <= now ? 'past' : ''} vectorEffect="non-scaling-stroke" />)}
      </svg>
      <input type="range" aria-label="Position in the stream" min={0} max={end} step={1} value={Math.round(now)} aria-valuetext={ms(now)} onChange={(e) => onSeek(Number(e.target.value))} />
    </div>
  );
}

const LABEL: Record<Part['kind'], string> = { text: '', thinking: 'Thinking', tool_call: 'Calls', tool_result: 'Tool result', other: '' };

function TurnView({ turn, fresh }: { turn: Turn; fresh?: boolean }) {
  return (
    <section className={fresh ? 'turn fresh' : 'turn'}>
      <h3>{turn.role}</h3>
      <div>{turn.parts.map((p, i) => (
        <div key={i} className={`part ${p.kind}`}>
          {LABEL[p.kind] && <p className="label">{LABEL[p.kind]} {p.name && <code>{p.name}</code>}</p>}
          {p.kind === 'tool_call' || p.kind === 'tool_result' ? <pre>{p.text}</pre> : <p className="pre">{p.text}</p>}
        </div>
      ))}</div>
    </section>
  );
}
