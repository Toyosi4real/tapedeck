import assert from 'node:assert/strict';
import { execFileSync } from 'node:child_process';
import { test } from 'node:test';
import type { TapeRequest } from '../../client/src/tape.ts';
import { curlFor } from '../src/curl.ts';

/** What curl would be given if the command were pasted into a shell. */
const given = (request: TapeRequest, provider = 'anthropic'): string[] => {
  const script = `curl() { printf '%s\\0' "$@"; }\n${curlFor(request, provider, 'http://localhost:4141')}`;
  return execFileSync('/bin/sh', ['-c', script], { env: { ANTHROPIC_API_KEY: 'from-the-shell', OPENAI_API_KEY: 'other' }, encoding: 'utf8' }).split('\0').slice(0, -1);
};

test('a copied command makes the same call, whatever the prompt holds', () => {
  const body = { model: 'm', stream: true, messages: [{ role: 'user', content: `it's $HOME, \`id\` and "quotes"\n\\ é` }] };
  const args = given({ method: 'POST', path: '/v1/messages', body });
  assert.deepEqual(args.slice(0, -1), ['-N', 'http://localhost:4141/anthropic/v1/messages', '-H', 'x-api-key: from-the-shell', '-H', 'anthropic-version: 2023-06-01', '-H', 'content-type: application/json', '--data-raw']);
  assert.deepEqual(JSON.parse(args.at(-1)!), body);
});

test('a copied command keeps the method and the address, and never holds a key', () => {
  assert.deepEqual(given({ method: 'GET', path: "/v1/models/org%2Fmy model?after=a%26b&q='" }, 'openai'), ["http://localhost:4141/openai/v1/models/org%2Fmy%20model?after=a%26b&q='", '-H', 'authorization: Bearer other']);
  assert.deepEqual(given({ method: 'DELETE', path: '/files/1' }, 'my-server'), ['-X', 'DELETE', 'http://localhost:4141/my-server/files/1']);
  assert.match(curlFor({ method: 'POST', path: '/v1/messages', body: {} }, 'anthropic', 'http://localhost:4141')!, /"x-api-key: \$ANTHROPIC_API_KEY"/);
  assert.equal(curlFor({ method: 'POST', path: '/v1/audio', body: '--tapedeck-form-boundary\r\n' }, 'openai', ''), null);
});
