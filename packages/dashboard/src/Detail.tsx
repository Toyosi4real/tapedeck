import { useMemo, useState } from 'react';
import { readRequest, readResponse, type Part, type Turn } from '../../client/src/transcript.ts';
import type { Resilience } from '../../client/src/faults.ts';
import type { Recording } from './api.ts';
import { CopyButton } from './Copy.tsx';
import { curlFor } from './curl.ts';
import { Deck } from './Deck.tsx';
import { count, money, ms, when } from './format.ts';
import { Attempts } from './Rehearsal.tsx';

export function Detail({ recording, running, pinned, onPin, runs, onSelect }: { recording: Recording; running: boolean; pinned: boolean; onPin(): void; runs: Resilience[]; onSelect(key: string): void }) {
  const { request, response, usage, costUsd } = recording;
  const [at, setAt] = useState<number | null>(null); // null shows the whole response
  const [raw, setRaw] = useState(false);
  const conversation = useMemo(() => readRequest(request), [request]);
  const answer = useMemo(() => readResponse(response, at ?? Infinity), [response, at]);
  const command = useMemo(() => curlFor(request, recording.provider, location.origin), [request, recording.provider]);
  // The run this call belongs to, if a fault was injected into it or into an attempt before it.
  const rehearsed = useMemo(() => {
    for (const run of runs) for (const call of run.faulted) if (call.attempts.some((a) => a.id === recording.id)) return { run, call };
    return null;
  }, [runs, recording.id]);

  return (
    <article>
      <header className="head">
        <h2>{recording.title}</h2>
        <button onClick={onPin} aria-pressed={pinned}>{pinned ? 'Now choose another call' : 'Compare with...'}</button>
        <dl className="facts">
          <div><dt>Model</dt><dd>{recording.model || 'not given'}</dd></div>
          {recording.source && <div><dt>{running ? 'Asked' : 'Answered'}</dt><dd>{answeredBy(recording, running)}</dd></div>}
          {recording.source && <div><dt>Tape</dt><dd>{recording.tape}</dd></div>}
          <div><dt>{recording.source ? 'Started' : 'Recorded'}</dt><dd>{when(recording.at)}</dd></div>
          {recording.durationMs !== undefined && <div><dt>Took</dt><dd>{ms(recording.durationMs)}{recording.firstMs !== undefined && recording.source !== 'replay' && response.chunks.length > 1 ? `, first piece after ${ms(recording.firstMs)}` : ''}</dd></div>}
          {usage && <div><dt>Tokens in</dt><dd>{count(usage.input + (usage.cacheRead ?? 0) + (usage.cacheWrite5m ?? 0) + (usage.cacheWrite1h ?? 0))}{usage.cacheRead ? ` (${count(usage.cacheRead)} from cache)` : ''}</dd></div>}
          {usage && <div><dt>Tokens out</dt><dd>{count(usage.output)}</dd></div>}
          <div><dt>Cost</dt><dd>{costUsd !== null ? money(costUsd) : recording.status === 'blocked' || rehearsed?.call.attempts.some((a) => a.id === recording.id && a.fault) ? 'nothing' : 'unknown'}</dd></div>
          {answer.stopReason && at === null && <div><dt>Stopped because</dt><dd>{answer.stopReason.replaceAll('_', ' ')}</dd></div>}
        </dl>
        {recording.error && <p className="error pre">{recording.error}</p>}
      </header>

      {rehearsed && <Attempts run={rehearsed.run} call={rehearsed.call} current={recording.id!} onSelect={onSelect} />}

      {response.chunks.length > 1 && <Deck response={response} at={at} onSeek={setAt} />}

      <div className="transcript">
        {conversation.system && <TurnView turn={{ role: 'system', parts: [{ kind: 'text', text: conversation.system }] }} />}
        {conversation.turns.map((t, i) => <TurnView key={i} turn={t} />)}
        {answer.turn.parts.length > 0 && <TurnView turn={answer.turn} fresh live={at !== null} />}
        {answer.error && <p className="error pre">{answer.error}</p>}
        {running && <p className="quiet">The answer appears here when the call finishes.</p>}
        {!running && response.chunks.length === 0 && !recording.error && <p className="quiet">The response was empty.</p>}
      </div>

      <section className="more">
        {conversation.tools.length > 0 && <p><strong>Tools offered</strong> {conversation.tools.join(', ')}</p>}
        <div className="actions">
          <button onClick={() => setRaw(!raw)} aria-expanded={raw}>{raw ? 'Hide raw data' : 'Show raw data'}</button>
          {command && <CopyButton text={command} label="Copy as curl" />}
        </div>
        {raw && <><h3>{request.method} {request.path}</h3><pre>{JSON.stringify(request.body ?? null, null, 2)}</pre><h3>Response, HTTP {response.status}</h3><pre>{response.chunks.map((c) => c.text ?? `(${c.base64?.length ?? 0} characters of binary data)`).join('')}</pre></>}
      </section>
    </article>
  );
}

/** A call that was stopped never left this computer, so nobody but Tapedeck answered it. */
function answeredBy({ source, status, response }: Recording, running: boolean): string {
  if (source === 'replay') return running ? 'the tape' : 'from tape';
  if (status === 'blocked') return 'by Tapedeck, which stopped it';
  if (running) return 'the provider';
  return response.status ? 'by the provider' : 'by nobody';
}

const LABEL: Record<Part['kind'], string> = { text: '', thinking: 'Thinking', tool_call: 'Calls', tool_result: 'Tool result', other: '' };

function TurnView({ turn, fresh, live }: { turn: Turn; fresh?: boolean; live?: boolean }) {
  return (
    <section className={`turn ${turn.role}${fresh ? ' fresh' : ''}${live ? ' playing' : ''}`}>
      <h3>{turn.role}</h3>
      <div>{turn.parts.map((p, i) => (
        <div key={i} className={`part ${p.kind}`}>
          {LABEL[p.kind] && <p className="label">{LABEL[p.kind]} {p.name && <code>{p.name}</code>}</p>}
          {p.kind === 'tool_call' || p.kind === 'tool_result' ? <pre>{p.text}</pre>
            : p.image ? <figure><img src={p.image} alt={`Picture sent by the ${turn.role}`} /><figcaption>{p.text.slice(1, -1)}</figcaption></figure>
            : <p className="pre">{p.text}</p>}
        </div>
      ))}</div>
    </section>
  );
}
