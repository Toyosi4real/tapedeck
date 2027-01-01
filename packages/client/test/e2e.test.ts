import assert from 'node:assert/strict';
import { execFile, spawn } from 'node:child_process';
import fs from 'node:fs/promises';
import os from 'node:os';
import path from 'node:path';
import { test, type TestContext } from 'node:test';
import { setTimeout as sleep } from 'node:timers/promises';
import { promisify } from 'node:util';
import Anthropic from '@anthropic-ai/sdk';
import OpenAI, { toFile } from 'openai';
import { Tapedeck, describeResilience, parseTape, readResponse, type Options, type Session } from '../src/index.ts';
import { fakeProvider } from './provider.ts';

const root = path.resolve(import.meta.dirname, '../../..');
const binary = path.join(root, 'bin/tapedeck');

async function setup(t: TestContext, options: Options = {}) {
  const provider = await fakeProvider();
  const tapes = await fs.mkdtemp(path.join(os.tmpdir(), 'tapedeck-'));
  const deck = await Tapedeck.start({ binary, tapes, upstreams: { anthropic: provider.url, openai: provider.url }, ...options });
  t.after(async () => { await deck.close(); provider.close(); await fs.rm(tapes, { recursive: true }); });
  return { provider, tapes, deck };
}
const claude = (s: Session): Anthropic => new Anthropic({ apiKey: 'test-key', baseURL: s.url('anthropic') });
const question = { model: 'claude-haiku-5-5', max_tokens: 500, messages: [{ role: 'user' as const, content: 'Weather?' }] };

test('the official Anthropic library gets the same stream live and replayed', async (t) => {
  const { provider, tapes, deck } = await setup(t);
  const ask = (mode: 'auto' | 'replay') => deck.withTape('weather', async (s) => await claude(s).messages.stream(question).finalMessage(), { mode });
  const live = await ask('auto');
  assert.equal(live.stop_reason, 'tool_use');
  assert.deepEqual(await ask('replay'), live);
  assert.equal(provider.calls(), 1);
  const tape = parseTape(await fs.readFile(path.join(tapes, 'weather.tape.json'), 'utf8'));
  assert.deepEqual(readResponse(tape.calls[0]!.response), {
    turn: { role: 'assistant', parts: [{ kind: 'text', text: 'Let me check the weather in Orl\u00e9ans.' }, { kind: 'tool_call', name: 'get_weather', text: '{\n  "city": "Orl\u00e9ans"\n}' }] },
    stopReason: 'tool_use', error: null,
  });
  assert.equal(tape.calls[0]!.usage!.output, 30);
  assert.ok(!JSON.stringify(tape).includes('test-key'));
});

test('the official OpenAI library works too', async (t) => {
  const { provider, deck } = await setup(t);
  const ask = (mode: 'auto' | 'replay') => deck.withTape('chat', async (s) => {
    let text = '';
    const stream = await new OpenAI({ apiKey: 'k', baseURL: s.url('openai') }).chat.completions.create({ model: 'some-model', stream: true, messages: [{ role: 'user', content: 'Hi' }] });
    for await (const part of stream) text += part.choices[0]?.delta.content ?? '';
    return text;
  }, { mode });
  assert.equal(await ask('auto'), 'Hello there');
  assert.equal(await ask('replay'), 'Hello there');
  assert.equal(provider.calls(), 1);
});

test('an audio file that is uploaded matches its recording, and another file does not', async (t) => {
  const { provider, tapes, deck } = await setup(t);
  const hear = (sound: number[], mode: 'auto' | 'replay') => deck.withTape('sound', async (s) => {
    // A new file each time, so the library also makes up a new boundary for the form.
    const file = await toFile(new Uint8Array(sound), 'hello.wav', { type: 'audio/wav' });
    return (await new OpenAI({ apiKey: 'k', baseURL: s.url('openai'), maxRetries: 0 }).audio.transcriptions.create({ model: 'some-model', file })).text;
  }, { mode });
  const sound = [0x52, 0x49, 0x46, 0x46, 0xff, 0x00, 0xfe];
  assert.equal(await hear(sound, 'auto'), 'Heard 1');
  assert.equal(await hear(sound, 'replay'), 'Heard 1');
  assert.equal(await hear([...sound, 0x41], 'auto'), 'Heard 2');
  await assert.rejects(hear([0x42], 'replay'), /has no recording of this request.*The closest recording differs in/s);
  assert.equal(provider.calls(), 2);
  assert.match(await fs.readFile(path.join(tapes, 'sound.tape.json'), 'utf8'), /"body": "--tapedeck-form-boundary/);
});

test('a missing recording fails at once and says what changed', async (t) => {
  const { provider, deck } = await setup(t);
  await deck.withTape('q', (s) => claude(s).messages.create(question), { mode: 'auto' });
  const started = Date.now();
  await assert.rejects(
    deck.withTape('q', (s) => claude(s).messages.create({ ...question, max_tokens: 501 }), { mode: 'replay' }),
    /max_tokens: recorded 500, received 501/,
  );
  assert.ok(Date.now() - started < 400, 'the library retried');
  assert.equal(provider.calls(), 1);
});

test('the spending limit reaches the app as a clear error', async (t) => {
  const { provider, deck } = await setup(t, { budgetUsd: 0.0001 });
  await assert.rejects(deck.withTape('q', (s) => claude(s).messages.create(question), { mode: 'auto' }), /could cost up to/);
  assert.equal(provider.calls(), 0);
});

test('a failed test keeps the old tape, and unused recordings can be reported', async (t) => {
  const { deck } = await setup(t);
  const ask = async (s: Session): Promise<string> => { const m = await claude(s).messages.create(question); return m.content[0]!.type === 'text' ? m.content[0]!.text : ''; };
  assert.equal(await deck.withTape('q', ask, { mode: 'record' }), 'Answer 1');
  await assert.rejects(deck.withTape('q', async (s) => { await ask(s); throw new Error('test failed'); }, { mode: 'record' }), /test failed/);
  assert.equal(await deck.withTape('q', ask, { mode: 'replay' }), 'Answer 1');
  await assert.rejects(deck.withTape('q', async () => {}, { mode: 'replay', allRecordingsUsed: true }), /1 recorded call was never made/);
});

test('the proxy ends with the program that started it, even after a crash', async (t) => {
  const { tapes } = await setup(t);
  const script = `import { Tapedeck } from ${JSON.stringify(path.join(import.meta.dirname, '../src/index.ts'))};
    const deck = await Tapedeck.start(${JSON.stringify({ binary, tapes })}); console.log(deck.url);`;
  const alive = (url: string): Promise<boolean> => fetch(url).then(() => true, () => false);
  const { stdout } = await promisify(execFile)(process.execPath, ['--input-type=module', '-e', script], { timeout: 10_000 });
  await sleep(200);
  assert.equal(await alive(stdout.trim()), false, 'after a normal end');

  const child = spawn(process.execPath, ['--input-type=module', '-e', `${script} setInterval(() => {}, 1000);`], { stdio: ['ignore', 'pipe', 'inherit'] });
  const url = await new Promise<string>((resolve) => child.stdout.once('data', (d: Buffer) => resolve(d.toString().trim())));
  assert.equal(await alive(url), true);
  child.kill('SIGKILL');
  await sleep(300);
  assert.equal(await alive(url), false, 'after a crash');
});

test('a missing or broken proxy gives a useful error', async () => {
  await assert.rejects(Tapedeck.start({ binary: '/nowhere/tapedeck' }), /Could not find the Tapedeck proxy/);
  await assert.rejects(Tapedeck.start({ binary: root }), /Could not start the Tapedeck proxy at ".*" \(EACCES\)/);
  await assert.rejects(Tapedeck.start({ binary: 'echo' }), /"echo" is not the Tapedeck proxy\. It printed "--child/);
  const { TAPEDECK_BIN, PATH } = process.env;
  Object.assign(process.env, { TAPEDECK_BIN: '', PATH: '/nowhere' });
  try { await assert.rejects(Tapedeck.start(), /Could not find the Tapedeck proxy at "tapedeck"/); } finally {
    if (TAPEDECK_BIN === undefined) delete process.env.TAPEDECK_BIN; else process.env.TAPEDECK_BIN = TAPEDECK_BIN;
    process.env.PATH = PATH;
  }
  await assert.rejects(Tapedeck.start({ binary, upstreams: { 'Bad Name': 'x' } }), /--upstream needs name=url/);
  const deck = await Tapedeck.start({ binary });
  const taken = await promisify(execFile)(binary, ['--port', new URL(deck.url).port]).then(() => '', (e: { stderr: string }) => e.stderr);
  assert.match(taken, /^tapedeck: port \d+ is already in use, perhaps by another Tapedeck\. Choose another with --port/);
  await deck.close();
  await assert.rejects(deck.session('a', 'auto'), /is not answering\. It may have stopped/);
  // A limit worked out from a setting that is missing must not turn into no limit at all.
  await assert.rejects(Tapedeck.start({ binary, budgetUsd: Number(undefined) }), /--budget and --speed need ordinary numbers/);
});

test('the Anthropic library rides out an injected rate limit, and waits as long as it is told', async (t) => {
  const { provider, deck } = await setup(t);
  const ask = async (s: Session): Promise<string> => { const m = await claude(s).messages.create(question); return m.content[0]!.type === 'text' ? m.content[0]!.text : ''; };
  assert.equal(await deck.withTape('q', ask, { mode: 'auto' }), 'Answer 1');
  const report = await deck.withTape('q', async (s) => {
    assert.equal(s.faults?.seed, 21);
    assert.equal(await ask(s), 'Answer 1');
    return await s.resilience();
  }, { mode: 'replay', faults: { seed: 21, rules: [{ call: 1, fault: 'rate_limit', retryAfter: 1 }] } });
  assert.deepEqual([report.injected, report.recovered, report.retries, report.gaveUp], [1, 1, 1, 0]);
  assert.deepEqual(report.faulted[0]!.attempts.map((a) => a.http), [429, 200]);
  assert.ok(report.waitedMs >= 950 && report.waitedMs < 3000, `the library waited ${report.waitedMs} ms after Retry-After: 1`);
  assert.match(describeResilience(report), /^1 fault injected into 1 of 1 call\. The app recovered it with 1 retry and 1\.\d s of waiting\.$/);
  assert.equal(provider.calls(), 1);
});

test('injected errors are the ones the official libraries know', async (t) => {
  const { provider, deck } = await setup(t);
  const chat = { model: 'some-model', messages: [{ role: 'user' as const, content: 'Hi' }] };
  await deck.withTape('q', async (s) => {
    await claude(s).messages.create(question);
    await new OpenAI({ apiKey: 'k', baseURL: s.url('openai') }).chat.completions.create(chat);
  }, { mode: 'auto' });

  const overloaded = await deck.withTape('q', (s) => new Anthropic({ apiKey: 'k', baseURL: s.url('anthropic'), maxRetries: 0 }).messages.create(question).then(() => null, (e: unknown) => e), { mode: 'replay', faults: 'overloaded' });
  assert.ok(overloaded instanceof Anthropic.InternalServerError);
  assert.equal(overloaded.status, 529);
  assert.deepEqual((overloaded.error as { error: object }).error, { type: 'overloaded_error', message: 'Overloaded' });
  assert.match(overloaded.requestID ?? '', /^req_/);

  const limited = await deck.withTape('q', (s) => new OpenAI({ apiKey: 'k', baseURL: s.url('openai'), maxRetries: 0 }).chat.completions.create(chat).then(() => null, (e: unknown) => e), { mode: 'replay', faults: 'rate-limit' });
  assert.ok(limited instanceof OpenAI.RateLimitError);
  assert.deepEqual([limited.status, limited.code, limited.type, limited.headers.get('retry-after')], [429, 'rate_limit_exceeded', 'requests', '1']);

  // An outage that outlasts the library's retries: the test fails, and says how to get the same faults again.
  await assert.rejects(
    deck.withTape('q', (s) => new Anthropic({ apiKey: 'k', baseURL: s.url('anthropic'), maxRetries: 1 }).messages.create(question), { mode: 'replay', faults: { scenario: 'outage', seed: 4 } }),
    (e: Error) => e instanceof Anthropic.InternalServerError && /Tapedeck injected faults \(outage\) with seed 4\. Set TAPEDECK_SEED=4 to get the same ones again\.$/.test(e.message),
  );
  await assert.rejects(deck.session('q', 'replay', 'rainy-day' as never), /unknown fault scenario "rainy-day": use rate-limit, overloaded, outage/);
  assert.equal(provider.calls(), 2);
});

test('a stream that is cut off fails in the app, and trying again gets all of it', async (t) => {
  const { provider, deck } = await setup(t);
  const ask = (s: Session) => claude(s).messages.stream(question).finalMessage();
  const whole = await deck.withTape('weather', ask, { mode: 'auto' });
  const session = await deck.session('weather', 'replay', { scenario: 'cut-stream', seed: 3 });
  await assert.rejects(ask(session));
  assert.deepEqual(await ask(session), whole);
  const { faults } = await session.finish(true);
  assert.deepEqual([faults!.injected, faults!.recovered, faults!.finished], [1, 1, true]);
  assert.match(faults!.faulted[0]!.attempts[0]!.note ?? '', /^connection cut after \d+ of \d+ pieces$/);
  const again = await deck.session('weather', 'replay', { scenario: 'cut-stream', seed: 3 });
  await assert.rejects(ask(again));
  assert.equal((await again.resilience()).faulted[0]!.attempts[0]!.note, faults!.faulted[0]!.attempts[0]!.note, 'the same seed cuts at the same place');
  assert.equal(provider.calls(), 1);
});
