import assert from 'node:assert/strict';
import { test } from 'node:test';
import { count, ms, when } from '../src/format.ts';

test('times change unit where they are rounded, not before', () => {
  assert.deepEqual([0, 12.4, 999.4, 999.6, 1000, 1949, 61_000].map(ms), ['0 ms', '12 ms', '999 ms', '1.0 s', '1.0 s', '1.9 s', '61.0 s']);
  assert.equal(count(1234567), '1,234,567');
});

test('a moment is told in local time, and with its day unless that is today', () => {
  const now = new Date(2026, 7, 14, 9, 30, 0);
  assert.equal(when(new Date(2026, 7, 14, 0, 0, 5).toISOString(), now), '00:00:05', 'midnight is not 24:00');
  assert.equal(when(new Date(2026, 7, 13, 23, 59, 59).toISOString(), now), '13 Aug 2026, 23:59:59', 'yesterday, though less than a day ago');
  assert.equal(when(new Date(2025, 7, 14, 9, 30, 0).toISOString(), now), '14 Aug 2025, 09:30:00', 'the same day of another year');
  assert.equal(when('0001-01-01T00:00:00Z', now).includes('Invalid'), false);
  assert.equal(when('soon', now), 'unknown');
});
