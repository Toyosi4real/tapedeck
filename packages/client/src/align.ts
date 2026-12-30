import { diffJson } from './diff.ts';
import { isObject, type Call, type Json } from './tape.ts';

/** The places of one call on the old and on the new recording. Undefined where it is missing. */
export type Pair = [before: number | undefined, after: number | undefined];

const leaves = (v: Json | undefined): number =>
  Array.isArray(v) ? v.reduce<number>((n, x) => n + leaves(x), 0) : isObject(v) ? Object.values(v).reduce<number>((n, x) => n + leaves(x), 0) : 1;

// Leaving a call out on each side costs as much as pairing two that have nothing in common but their path.
const ALONE = 0.5;
const COMPARED = 10_000;

/** From 0 for the same request to 1 for one with nothing in common. Calls to different places are never the same call. */
function distance(a: Call, b: Call, closely: boolean): number {
  if (a.request.method !== b.request.method || a.request.path !== b.request.path) return Infinity;
  if (a.key === b.key) return 0;
  if (!closely) return ALONE;
  return Math.min(1, diffJson(a.request.body, b.request.body).length / Math.max(leaves(a.request.body), leaves(b.request.body), 1));
}

/**
 * Finds which calls of two recordings belong together, keeping their order. Compared by number
 * alone, one call added at the start would make every call after it look changed.
 */
export function alignCalls(before: Call[], after: Call[]): Pair[] {
  const same = (a: Call | undefined, b: Call | undefined): boolean => !!a && !!b && distance(a, b, false) === 0;
  let start = 0;
  while (same(before[start], after[start])) start++;
  let end = 0;
  while (end < Math.min(before.length, after.length) - start && same(before.at(-1 - end), after.at(-1 - end))) end++;

  const x = before.slice(start, before.length - end);
  const y = after.slice(start, after.length - end);
  const closely = x.length * y.length <= COMPARED; // reading every pair of two very long tapes would take minutes
  const width = y.length + 1;
  const apart = x.map((a) => y.map((b) => distance(a, b, closely)));
  // The least it costs to match what is left from each place on, filled from the end.
  const cost = new Float64Array((x.length + 1) * width);
  for (let i = x.length; i >= 0; i--) {
    for (let j = y.length; j >= 0; j--) {
      if (i === x.length || j === y.length) cost[i * width + j] = ALONE * (x.length - i + y.length - j);
      else cost[i * width + j] = Math.min(apart[i]![j]! + cost[(i + 1) * width + j + 1]!, ALONE + cost[(i + 1) * width + j]!, ALONE + cost[i * width + j + 1]!);
    }
  }
  const pairs: Pair[] = Array.from({ length: start }, (_, i) => [i, i]);
  let i = 0;
  let j = 0;
  while (i < x.length || j < y.length) {
    const left = cost[i * width + j]!;
    if (i < x.length && j < y.length && left === apart[i]![j]! + cost[(i + 1) * width + j + 1]!) pairs.push([start + i++, start + j++]);
    else if (i < x.length && (j === y.length || left === ALONE + cost[(i + 1) * width + j]!)) pairs.push([start + i++, undefined]);
    else pairs.push([undefined, start + j++]);
  }
  for (let k = end; k > 0; k--) pairs.push([before.length - k, after.length - k]);
  return pairs;
}
