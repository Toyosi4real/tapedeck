import assert from 'node:assert/strict';
import { test } from 'node:test';
import { headline, WELCOME } from '../src/headline.ts';

test('the headline does not promise a recording that is not made', () => {
  const none = { mode: 'auto', live: 0, replays: 0, saved: 0 };
  assert.equal(headline({ ...none, live: 2 }), 'Recording. The next run is free.');
  assert.equal(headline({ ...none, mode: 'pass', live: 2 }), 'Passing calls through. Nothing is recorded.');
  assert.equal(headline({ ...none, mode: 'replay' }), 'No call has been answered yet', 'every call was stopped');
  assert.equal(headline({ ...none, mode: 'replay', replays: 3 }), 'Played from tape, free of charge', 'replays of a model without a price');
  assert.equal(headline({ ...none, live: 1, replays: 3, saved: 0.0042 }), 'Replays have saved you $0.0042');
  assert.deepEqual(Object.keys(WELCOME).sort(), ['auto', 'pass', 'record', 'replay']);
});
