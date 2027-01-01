import { useMemo } from 'react';
import { diffJson, diffWords } from '../../client/src/diff.ts';
import { nameData, outcomeText } from '../../client/src/transcript.ts';
import type { Json } from '../../client/src/tape.ts';
import type { Recording } from './api.ts';
import { count, money, ms } from './format.ts';

/** Both streams on one clock, so a slower start or a longer pause is plain to see. */
function Race({ calls }: { calls: Recording[] }) {
  const ends = calls.map((c) => c.response.chunks.at(-1)?.atMs ?? 0);
  const longest = Math.max(...ends, 1);
  return (
    <section className="race" aria-label="When each answer arrived">
      {calls.map((c, i) => {
        const first = c.response.chunks[0]?.atMs ?? 0;
        return (
          <div key={i}>
            <p><strong>{c.title}</strong>first piece after {ms(first)}, finished after {ms(ends[i]!)}</p>
            <svg viewBox="0 0 1000 56" preserveAspectRatio="none" aria-hidden="true">
              <line className="axis" x1="0" x2="1000" y1="28" y2="28" />
              <rect x="0" y="27" height="2" width={(first / longest) * 994} />
              {c.response.chunks.map((k, n) => <line key={n} x1={3 + (k.atMs / longest) * 994} x2={3 + (k.atMs / longest) * 994} y1="8" y2="48" />)}
            </svg>
          </div>
        );
      })}
      <footer><span>0 s</span><span>{ms(longest / 2)}</span><span>{ms(longest)}</span></footer>
    </section>
  );
}

export function Compare({ before, after, onClose }: { before: Recording; after: Recording; onClose(): void }) {
  const request = useMemo(() => diffJson(before.request.body, after.request.body), [before, after]);
  const words = useMemo(() => diffWords(outcomeText(before.response), outcomeText(after.response)), [before, after]);
  const row = (name: string, read: (r: Recording) => string) => <tr><th scope="row">{name}</th><td>{read(before)}</td><td>{read(after)}</td></tr>;
  return (
    <article>
      <header className="head"><h2>Compare</h2><button onClick={onClose}>Stop comparing</button></header>
      <Race calls={[before, after]} />
      <div className="more">
        <table>
          <thead><tr><td /><th scope="col">{before.title}</th><th scope="col">{after.title}</th></tr></thead>
          <tbody>
            {row('Model', (r) => r.model || 'not given')}
            {before.response.status !== after.response.status && row('Status', (r) => `HTTP ${r.response.status}`)}
            {row('Tokens out', (r) => (r.usage ? count(r.usage.output) : 'unknown'))}
            {row('Cost', (r) => (r.costUsd === null ? 'unknown' : money(r.costUsd)))}
          </tbody>
        </table>
        <h3>What was asked</h3>
        {request.length === 0 ? <p className="quiet">The requests are the same.</p> : (
          <ul className="changes">{request.map((c) => <li key={c.path}><code>{c.path}</code><Value sign="−" kind="del" value={nameData(c.before)} /><Value sign="+" kind="add" value={nameData(c.after)} /></li>)}</ul>
        )}
        <h3>What was answered</h3>
        {words.every((w) => w.kind === 'same') ? <p className="quiet">The answers are the same.</p>
          : <p className="pre words">{words.map((w, i) => (w.kind === 'same' ? <span key={i}>{w.text}</span> : w.kind === 'add' ? <ins key={i}>{w.text}</ins> : <del key={i}>{w.text}</del>))}</p>}
      </div>
    </article>
  );
}

const Value = ({ sign, kind, value }: { sign: string; kind: string; value: Json | undefined }) => <pre className={kind}><span aria-label={kind === 'add' ? 'added' : 'removed'}>{sign}</span> {value === undefined ? '(not there)' : typeof value === 'string' ? value : JSON.stringify(value, null, 2)}</pre>;
