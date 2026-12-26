import { isObject, type Json } from './tape.ts';

export interface Change { path: string; before: Json | undefined; after: Json | undefined }

/** Every place where two JSON values differ. */
export function diffJson(a: Json | undefined, b: Json | undefined, path = ''): Change[] {
  if (isObject(a) && isObject(b)) {
    return [...new Set([...Object.keys(a), ...Object.keys(b)])].sort().flatMap((k) => diffJson(a[k], b[k], path ? `${path}.${k}` : k));
  }
  if (Array.isArray(a) && Array.isArray(b)) {
    return Array.from({ length: Math.max(a.length, b.length) }, (_, i) => diffJson(a[i], b[i], `${path}[${i}]`)).flat();
  }
  return Object.is(a, b) ? [] : [{ path: path || '(whole value)', before: a, after: b }];
}

export interface Piece { kind: 'same' | 'add' | 'del'; text: string }

/** Word-by-word comparison of two texts, for seeing how a model's answer changed. */
export function diffWords(before: string, after: string): Piece[] {
  const split = (s: string): string[] => s.match(/\s+|[^\s]+/g) ?? [];
  const a = split(before);
  const b = split(after);
  let start = 0;
  while (start < a.length && start < b.length && a[start] === b[start]) start++;
  let end = 0;
  while (end < a.length - start && end < b.length - start && a[a.length - 1 - end] === b[b.length - 1 - end]) end++;
  const pieces: Piece[] = [];
  const push = (kind: Piece['kind'], text: string): void => {
    const last = pieces.at(-1);
    if (last?.kind === kind) last.text += text; else if (text) pieces.push({ kind, text });
  };
  push('same', a.slice(0, start).join(''));
  const x = a.slice(start, a.length - end);
  const y = b.slice(start, b.length - end);
  if (x.length * y.length > 4_000_000) { // too much to compare word by word in a browser
    push('del', x.join(''));
    push('add', y.join(''));
  } else {
    // Longest common subsequence, filled from the end so it can be read from the start.
    const width = y.length + 1;
    const table = new Uint32Array((x.length + 1) * width);
    for (let i = x.length - 1; i >= 0; i--) {
      for (let j = y.length - 1; j >= 0; j--) {
        table[i * width + j] = x[i] === y[j] ? table[(i + 1) * width + j + 1]! + 1 : Math.max(table[(i + 1) * width + j]!, table[i * width + j + 1]!);
      }
    }
    let i = 0;
    let j = 0;
    while (i < x.length || j < y.length) {
      if (i < x.length && j < y.length && x[i] === y[j]) { push('same', x[i]!); i++; j++; }
      else if (i < x.length && (j === y.length || table[(i + 1) * width + j]! >= table[i * width + j + 1]!)) push('del', x[i++]!);
      else push('add', y[j++]!);
    }
  }
  push('same', a.slice(a.length - end).join(''));
  return group(pieces);
}

/** Joins changes that only have a space between them, so a rewritten phrase reads as one change. */
function group(pieces: Piece[]): Piece[] {
  const result: Piece[] = [];
  let del = '';
  let add = '';
  const flush = (): void => {
    if (del) result.push({ kind: 'del', text: del });
    if (add) result.push({ kind: 'add', text: add });
    del = add = '';
  };
  for (const [i, p] of pieces.entries()) {
    if (p.kind === 'del') del += p.text;
    else if (p.kind === 'add') add += p.text;
    else if (/^[^\S\n]+$/.test(p.text) && (del || add) && i < pieces.length - 1) { del += p.text; add += p.text; }
    else { flush(); result.push(p); }
  }
  flush();
  return result;
}
