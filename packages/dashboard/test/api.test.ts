import assert from 'node:assert/strict';
import { test } from 'node:test';
import { withCall, type Entry } from '../src/api.ts';

test('the list forgets the calls that the proxy no longer keeps', () => {
  const entry = (id: number, status: Entry['status'] = 'done') => ({ id, status }) as Entry;
  let calls = new Map<number, Entry>();
  for (let id = 1; id <= 503; id++) calls = withCall(calls, entry(id, 'running'));
  assert.deepEqual([calls.size, Math.min(...calls.keys()), Math.max(...calls.keys())], [500, 4, 503]);
  calls = withCall(calls, entry(503));
  assert.deepEqual([calls.size, calls.get(503)!.status], [500, 'done']);
  assert.equal(withCall(calls, entry(2)).has(2), false, 'a late change to a call that is gone');
});
