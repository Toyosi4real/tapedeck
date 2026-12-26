import { useMemo } from 'react';
import { diffJson, diffWords } from '../../client/src/diff.ts';
import { answerText } from '../../client/src/transcript.ts';
import type { Json } from '../../client/src/tape.ts';
import type { Recording } from './api.ts';
import { count, money, ms } from './format.ts';

export function Compare({ before, after, onClose }: { before: Recording; after: Recording; onClose(): void }) {
  const request = useMemo(() => diffJson(before.request.body, after.request.body), [before, after]);
  const words = useMemo(() => diffWords(answerText(before.response), answerText(after.response)), [before, after]);
  const row = (name: string, read: (r: Recording) => string) => <tr><th scope="row">{name}</th><td>{read(before)}</td><td>{read(after)}</td></tr>;
  return (
    <article>
      <header className="head"><h2>Compare</h2><button onClick={onClose}>Stop comparing</button></header>
      <div className="more">
        <table>
          <thead><tr><td /><th scope="col">{before.title}</th><th scope="col">{after.title}</th></tr></thead>
          <tbody>
            {row('Model', (r) => r.model || 'not given')}
            {row('Tokens out', (r) => (r.usage ? count(r.usage.output) : 'unknown'))}
            {row('Cost', (r) => (r.costUsd === null ? 'unknown' : money(r.costUsd)))}
            {row('First piece', (r) => (r.response.chunks[0] ? ms(r.response.chunks[0].atMs) : 'none'))}
            {row('Total time', (r) => ms(r.response.chunks.at(-1)?.atMs ?? 0))}
          </tbody>
        </table>
        <h3>What was asked</h3>
        {request.length === 0 ? <p className="quiet">The requests are the same.</p> : (
          <ul className="changes">{request.map((c) => <li key={c.path}><code>{c.path}</code><Value sign="−" kind="del" value={c.before} /><Value sign="+" kind="add" value={c.after} /></li>)}</ul>
        )}
        <h3>What was answered</h3>
        {words.every((w) => w.kind === 'same') ? <p className="quiet">The answers are the same.</p>
          : <p className="pre words">{words.map((w, i) => (w.kind === 'same' ? <span key={i}>{w.text}</span> : w.kind === 'add' ? <ins key={i}>{w.text}</ins> : <del key={i}>{w.text}</del>))}</p>}
      </div>
    </article>
  );
}

const Value = ({ sign, kind, value }: { sign: string; kind: string; value: Json | undefined }) => <pre className={kind}><span aria-label={kind === 'add' ? 'added' : 'removed'}>{sign}</span> {value === undefined ? '(not there)' : typeof value === 'string' ? value : JSON.stringify(value, null, 2)}</pre>;
