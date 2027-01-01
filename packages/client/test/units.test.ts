import assert from 'node:assert/strict';
import { execFile, spawn } from 'node:child_process';
import { once } from 'node:events';
import fs from 'node:fs/promises';
import os from 'node:os';
import path from 'node:path';
import { test } from 'node:test';
import { money } from '../src/money.ts';
import { alignCalls, checkTape, defaultMode, describeResilience, diffJson, diffWords, faultPlan, nameData, outcomeText, parseTape, readRequest, readResponse, repeatHint, type Call, type Json, type Resilience, type Tape } from '../src/index.ts';

const call = (over: Partial<Call> = {}): Call => ({ key: 'k', at: '2026-01-01T00:00:00Z', provider: 'anthropic', request: { method: 'POST', path: '/v1/messages', body: {} }, response: { status: 200, contentType: 'application/json', chunks: [] }, ...over });
const stream = (...events: object[]) => ({ status: 200, contentType: 'text/event-stream', chunks: events.map((e, i) => ({ atMs: i * 10, text: `data: ${JSON.stringify(e)}\n\n` })) });

test('reads requests from all three formats', () => {
  const anthropic = readRequest({ method: 'POST', path: '/v1/messages', body: { model: 'm', max_tokens: 5, system: [{ type: 'text', text: 'Be kind' }], tools: [{ name: 'look' }], messages: [{ role: 'user', content: 'Hi' }, { role: 'assistant', content: [{ type: 'tool_use', name: 'look', input: { a: 1 } }] }, { role: 'user', content: [{ type: 'tool_result', content: [{ type: 'text', text: 'seen' }] }, { type: 'image' }] }] } });
  assert.deepEqual(anthropic, {
    system: 'Be kind', tools: ['look'], settings: { max_tokens: 5 },
    turns: [{ role: 'user', parts: [{ kind: 'text', text: 'Hi' }] }, { role: 'assistant', parts: [{ kind: 'tool_call', name: 'look', text: '{\n  "a": 1\n}' }] }, { role: 'user', parts: [{ kind: 'tool_result', text: 'seen' }, { kind: 'other', name: 'image', text: '(image content)' }] }],
  });
  const chat = readRequest({ method: 'POST', path: '/v1/chat/completions', body: { messages: [{ role: 'developer', content: 'Be kind' }, { role: 'assistant', content: null, tool_calls: [{ function: { name: 'look', arguments: '{"a":1}' } }] }, { role: 'tool', content: 'seen' }] } });
  assert.equal(chat.system, 'Be kind');
  assert.deepEqual(chat.turns.map((t) => t.parts[0]!.kind), ['tool_call', 'tool_result']);
  const responses = readRequest({ method: 'POST', path: '/v1/responses', body: { instructions: 'Be kind', input: [{ role: 'user', content: [{ type: 'input_text', text: 'Hi' }] }, { type: 'function_call', name: 'look', arguments: '{}' }, { type: 'function_call_output', output: 'seen' }] } });
  assert.deepEqual(responses.turns.map((t) => [t.role, t.parts[0]!.kind]), [['user', 'text'], ['assistant', 'tool_call'], ['tool', 'tool_result']]);
});

test('reads streams part way through, and tool calls that arrive mixed together', () => {
  const s = stream(
    { choices: [{ delta: { tool_calls: [{ index: 0, function: { name: 'a', arguments: '{"x"' } }, { index: 1, function: { name: 'b', arguments: '{' } }] } }] },
    { choices: [{ delta: { tool_calls: [{ index: 1, function: { arguments: '}' } }, { index: 0, function: { arguments: ':1}' } }] }, finish_reason: 'tool_calls' }] },
  );
  assert.deepEqual(readResponse(s).turn.parts, [{ kind: 'tool_call', name: 'a', text: '{\n  "x": 1\n}' }, { kind: 'tool_call', name: 'b', text: '{}' }]);
  assert.equal(readResponse(s, 5).stopReason, null);
  assert.equal(readResponse(s, 5).turn.parts[0]!.text, '{"x"');
  assert.deepEqual(readResponse(stream({ type: 'response.output_text.delta', output_index: 0, content_index: 0, delta: 'Hi' }, { type: 'response.completed', response: { status: 'completed' } })), { turn: { role: 'assistant', parts: [{ kind: 'text', text: 'Hi' }] }, stopReason: 'completed', error: null });
  assert.equal(readResponse(stream({ type: 'error', error: { type: 'overloaded_error', message: 'Busy' } })).error, 'Busy');
});

test('reads refusals, reasoning and unfinished answers from OpenAI', () => {
  const whole = (body: object) => readResponse({ status: 200, contentType: 'application/json', chunks: [{ atMs: 1, text: JSON.stringify(body) }] });
  assert.deepEqual(whole({ choices: [{ message: { role: 'assistant', content: null, refusal: 'I cannot help with that.' }, finish_reason: 'stop' }] }).turn.parts, [{ kind: 'text', text: 'I cannot help with that.' }]);
  const chat = stream({ choices: [{ delta: { refusal: 'I cannot ' } }] }, { choices: [{ delta: { refusal: 'help.' }, finish_reason: 'stop' }] });
  assert.deepEqual(readResponse(chat).turn.parts, [{ kind: 'text', text: 'I cannot help.' }]);
  const responses = stream(
    { type: 'response.reasoning_summary_text.delta', output_index: 0, summary_index: 0, delta: 'Weighing ' },
    { type: 'response.reasoning_summary_text.delta', output_index: 0, summary_index: 0, delta: 'it up.' },
    { type: 'response.refusal.delta', output_index: 1, content_index: 0, delta: 'No.' },
    { type: 'response.incomplete', response: { status: 'incomplete', incomplete_details: { reason: 'max_output_tokens' } } },
  );
  assert.deepEqual(readResponse(responses), { turn: { role: 'assistant', parts: [{ kind: 'thinking', text: 'Weighing it up.' }, { kind: 'text', text: 'No.' }] }, stopReason: 'max_output_tokens', error: null });
  const failed = readResponse(stream({ type: 'response.failed', response: { status: 'failed', error: { code: 'server_error', message: 'The model failed.' } } }));
  assert.deepEqual([failed.stopReason, failed.error], ['failed', 'The model failed.']);
  assert.equal(whole({ status: 'incomplete', incomplete_details: { reason: 'max_output_tokens' }, output: [] }).stopReason, 'max_output_tokens');
});

test('shows an answer that is not a conversation as it is', () => {
  const said = (body: object) => outcomeText({ status: 200, contentType: 'application/json', chunks: [{ atMs: 0, text: JSON.stringify(body) }] });
  assert.equal(said({ input_tokens: 12 }), '{\n  "input_tokens": 12\n}');
  assert.notEqual(said({ data: [{ id: 'model-a' }] }), said({ data: [{ id: 'model-b' }] }), 'two lists of models compared as the same');
  const embedding = Array.from({ length: 1536 }, (_, i) => i / 10);
  assert.equal(said({ data: [{ embedding }] }), '{\n  "data": [\n    {\n      "embedding": "(0, 0.1, 0.2 and 1533 more numbers)"\n    }\n  ]\n}');
  assert.equal(said({ data: [{ b64_json: 'A'.repeat(5000) }] }).includes('"(5000 characters)"'), true);
  assert.equal(said({ content: [], stop_reason: 'end_turn' }), '');
});

test('keeps several answers to one question apart', () => {
  const choice = (index: number, content: string, finish_reason: string | null = null) => ({ index, delta: { content }, finish_reason });
  const wanted = [{ kind: 'other', text: '(answer 1 of 2)' }, { kind: 'text', text: 'Yes, sir.' }, { kind: 'other', text: '(answer 2 of 2)' }, { kind: 'text', text: 'No way' }];
  const streamed = readResponse(stream({ choices: [choice(1, 'No ')] }, { choices: [choice(0, 'Yes, ')] }, { choices: [choice(0, 'sir.', 'stop'), choice(1, 'way', 'length')] }));
  assert.deepEqual([streamed.turn.parts, streamed.stopReason], [wanted, 'stop']);
  const body = { choices: [{ index: 0, message: { content: 'Yes, sir.' }, finish_reason: 'stop' }, { index: 1, message: { content: 'No way' }, finish_reason: 'length' }] };
  const whole = readResponse({ status: 200, contentType: 'application/json', chunks: [{ atMs: 0, text: JSON.stringify(body) }] });
  assert.deepEqual([whole.turn.parts, whole.stopReason], [wanted, 'stop']);
});

test('reads tools that the provider runs itself', () => {
  const search = { type: 'web_search_tool_result', tool_use_id: 't', content: [{ type: 'web_search_result', title: 'Orleans', url: 'https://example.com/o', encrypted_content: 'x' }, { type: 'web_search_result', title: 'Weather', url: 'https://example.com/w' }] };
  const found = { kind: 'tool_result', name: 'web_search', text: 'Orleans\nhttps://example.com/o\n\nWeather\nhttps://example.com/w' };
  const start = (index: number, content_block: object) => ({ type: 'content_block_start', index, content_block });
  assert.deepEqual(readResponse(stream(
    start(0, { type: 'mcp_tool_use', name: 'find', input: {} }), { type: 'content_block_delta', index: 0, delta: { type: 'input_json_delta', partial_json: '{"a":1}' } }, start(1, search),
  )).turn.parts, [{ kind: 'tool_call', name: 'find', text: '{\n  "a": 1\n}' }, found]);
  const asked = readRequest({ method: 'POST', path: '/', body: { messages: [{ role: 'assistant', content: [{ type: 'code_execution_tool_result', content: { type: 'code_execution_result', stdout: 'hi', return_code: 0 } }, { type: 'web_search_tool_result', content: { type: 'web_search_tool_result_error', error_code: 'too_many_requests' } }] }] } });
  assert.deepEqual(asked.turns[0]!.parts.map((p) => p.text), ['{\n  "stdout": "hi",\n  "return_code": 0\n}', '{\n  "error_code": "too_many_requests"\n}']);

  const items = [
    { type: 'web_search_call', id: 'ws_1', status: 'completed', action: { type: 'search', query: 'weather' } },
    { type: 'mcp_call', id: 'mcp_1', name: 'find', arguments: '{"a":1}', output: 'two', error: null },
    { type: 'custom_tool_call', name: 'patch', input: 'line one' },
  ];
  const parts = [
    { kind: 'tool_call', name: 'web_search', text: '{\n  "action": {\n    "type": "search",\n    "query": "weather"\n  }\n}' },
    { kind: 'tool_call', name: 'find', text: '{\n  "a": 1\n}' }, { kind: 'tool_result', text: 'two' },
    { kind: 'tool_call', name: 'patch', text: 'line one' },
  ];
  assert.deepEqual(readResponse({ status: 200, contentType: 'application/json', chunks: [{ atMs: 0, text: JSON.stringify({ output: items }) }] }).turn.parts, parts);
  assert.deepEqual(readResponse(stream(...items.flatMap((item, output_index) => [{ type: 'response.output_item.added', output_index, item: { ...item, action: null } }, { type: 'response.output_item.done', output_index, item }]))).turn.parts, parts);
  assert.deepEqual(readRequest({ method: 'POST', path: '/', body: { input: [items[0] as unknown as Json, { type: 'custom_tool_call_output', output: [{ type: 'input_text', text: 'done' }] }] } }).turns, [{ role: 'assistant', parts: [parts[0]] }, { role: 'tool', parts: [{ kind: 'tool_result', text: 'done' }] }]);
  // Pictures would bury everything else in the conversation.
  const picture = `data:image/png;base64,${'A'.repeat(5000)}`;
  const drawn = readRequest({ method: 'POST', path: '/', body: { input: [{ type: 'image_generation_call', id: 'ig_1', result: 'A'.repeat(5000) }, { type: 'computer_call_output', output: { type: 'computer_screenshot', image_url: picture } }, { type: 'shell_call_output', output: [{ stdout: 'ok' }] }, { type: 'function_call_output', output: 'plain' }] } });
  assert.deepEqual(drawn.turns.map((t) => t.parts[0]!.text), ['{}', '{\n  "type": "computer_screenshot",\n  "image_url": "(image/png, 5022 characters)"\n}', '[\n  {\n    "stdout": "ok"\n  }\n]', 'plain']);
});

test('finds pictures in all three formats, and leaves those on a website there', () => {
  const data = 'iVBORw0KGgo='.repeat(300);
  const url = `data:image/png;base64,${data}`;
  const seen = (block: object) => readRequest({ method: 'POST', path: '/', body: { messages: [{ role: 'user', content: [block as Json] }] } }).turns[0]!.parts[0]!;
  const shown = { kind: 'other', name: 'image', text: '(image/png, 3 KB)', image: url };
  assert.deepEqual(seen({ type: 'image', source: { type: 'base64', media_type: 'image/png', data } }), shown);
  assert.deepEqual(seen({ type: 'image_url', image_url: { url } }), shown);
  assert.deepEqual(seen({ type: 'input_image', image_url: url }), shown);
  for (const block of [{ type: 'image', source: { type: 'url', url: 'https://example.com/a.png' } }, { type: 'image_url', image_url: { url: 'https://example.com/a.png' } }]) {
    assert.deepEqual(seen(block), { kind: 'other', name: 'image', text: '(image at https://example.com/a.png)' });
  }
  for (const block of [{ type: 'input_image', file_id: 'file_1' }, { type: 'image_url', image_url: { url: 'data:text/html;base64,PGI+' } }]) assert.equal(seen(block).image, undefined);
});

test('names the documents an app sent, and shows those that are text', () => {
  const data = 'JVBERi0xLjQK'.repeat(300);
  const seen = (block: object) => readRequest({ method: 'POST', path: '/', body: { messages: [{ role: 'user', content: [block as Json] }] } }).turns[0]!.parts[0]!;
  const document = (text: string) => ({ kind: 'other', name: 'document', text });
  assert.deepEqual(seen({ type: 'document', title: 'Terms', source: { type: 'base64', media_type: 'application/pdf', data } }), document('Terms\n(application/pdf, 3 KB)'));
  assert.deepEqual(seen({ type: 'document', source: { type: 'text', media_type: 'text/plain', data: 'Be kind.' } }), document('Be kind.'));
  assert.deepEqual(seen({ type: 'document', source: { type: 'content', content: [{ type: 'text', text: 'One' }, { type: 'text', text: 'Two' }] } }), document('One\nTwo'));
  assert.deepEqual(seen({ type: 'document', source: { type: 'url', url: 'https://example.com/a.pdf' } }), document('(document at https://example.com/a.pdf)'));
  assert.deepEqual(seen({ type: 'file', file: { filename: 'terms.pdf', file_data: `data:application/pdf;base64,${data}` } }), document('terms.pdf\n(application/pdf, 3 KB)'));
  assert.deepEqual(seen({ type: 'input_file', file_id: 'file_1' }), document('(document at file_1)'));
});

test('reads the words of a spoken answer, and names a sound that was sent', () => {
  const body = { choices: [{ message: { role: 'assistant', content: null, audio: { id: 'a', data: 'AAAA', transcript: 'Good morning.' } }, finish_reason: 'stop' }] };
  const spoken = [{ kind: 'text', text: 'Good morning.' }];
  assert.deepEqual(readResponse({ status: 200, contentType: 'application/json', chunks: [{ atMs: 0, text: JSON.stringify(body) }] }).turn.parts, spoken);
  assert.deepEqual(readResponse(stream({ choices: [{ index: 0, delta: { audio: { transcript: 'Good ' } } }] }, { choices: [{ index: 0, delta: { audio: { data: 'AAAA' } } }] }, { choices: [{ index: 0, delta: { audio: { transcript: 'morning.' } } }] })).turn.parts, spoken);
  const asked = readRequest({ method: 'POST', path: '/', body: { messages: [{ role: 'user', content: [{ type: 'input_audio', input_audio: { format: 'wav', data: 'A'.repeat(4096) } }] }] } });
  assert.deepEqual(asked.turns[0]!.parts, [{ kind: 'other', name: 'sound', text: '(wav, 3 KB)' }]);
});

test('reads tools that take text instead of fields', () => {
  const wanted = [{ kind: 'tool_call', name: 'patch', text: '*** Begin' }];
  const asked = readRequest({ method: 'POST', path: '/', body: { tools: [{ type: 'custom', custom: { name: 'patch' } }], messages: [{ role: 'assistant', content: null, tool_calls: [{ id: 'c', type: 'custom', custom: { name: 'patch', input: '*** Begin' } }] }] } });
  assert.deepEqual([asked.tools, asked.turns[0]!.parts], [['patch'], wanted]);
  const piece = (custom: object) => ({ choices: [{ index: 0, delta: { tool_calls: [{ index: 0, custom }] } }] });
  assert.deepEqual(readResponse(stream(piece({ name: 'patch', input: '*** ' }), piece({ input: 'Begin' }))).turn.parts, wanted);
});

test('reads the older format that continues a text', () => {
  const asked = readRequest({ method: 'POST', path: '/v1/completions', body: { model: 'm', prompt: 'Once upon', max_tokens: 5 } });
  assert.deepEqual([asked.turns, asked.settings], [[{ role: 'user', parts: [{ kind: 'text', text: 'Once upon' }] }], { max_tokens: 5 }]);
  const told = [{ kind: 'text', text: ' a time' }];
  assert.deepEqual(readResponse(stream({ choices: [{ index: 0, text: ' a' }] }, { choices: [{ index: 0, text: ' time', finish_reason: 'stop' }] })).turn.parts, told);
  assert.deepEqual(readResponse({ status: 200, contentType: 'application/json', chunks: [{ atMs: 0, text: JSON.stringify({ choices: [{ text: ' a time' }] }) }] }).turn.parts, told);
});

test('reads an upload field by field', () => {
  const field = (head: string, value: string) => `--tapedeck-form-boundary\r\nContent-Disposition: form-data; ${head}\r\n\r\n${value}\r\n`;
  const body = `${field('name="model"', 'whisper-1')}${field('name="prompt"', 'Two\r\n\r\nparts')}${field('name="file"; filename="hello.wav"\r\nContent-Type: audio/wav', 'RIFF\ufffd')}--tapedeck-form-boundary--\r\n\n(not all of this is text, sha256 0)`;
  const said = (text: string) => readRequest({ method: 'POST', path: '/v1/audio/transcriptions', body: text }).turns;
  assert.deepEqual(said(body), [{ role: 'user', parts: [{ kind: 'text', text: 'model: whisper-1\nprompt: Two\r\n\r\nparts\nfile: hello.wav (audio/wav)' }] }]);
  assert.deepEqual(said('plain text'), [{ role: 'user', parts: [{ kind: 'text', text: 'plain text' }] }]);
});

test('names the pictures in a change, and leaves everything else whole', () => {
  const data = 'iVBORw0KGgo='.repeat(300);
  assert.equal(nameData(`data:image/png;base64,${data}`), '(image/png, 3622 characters)');
  assert.deepEqual(nameData([{ type: 'image', source: { data, media_type: 'image/png' } }, null, 'a '.repeat(3000)]), [{ type: 'image', source: { data: '(3600 characters)', media_type: 'image/png' } }, null, 'a '.repeat(3000)]);
  assert.deepEqual([nameData(undefined), nameData(null), nameData(0)], [undefined, null, 0]);
});

test('an answer that is only an error still has something to compare', () => {
  const refused = (message: string) => ({ status: 400, contentType: 'application/json', chunks: [{ atMs: 1, text: JSON.stringify({ type: 'error', error: { type: 'invalid_request_error', message } }) }] });
  assert.equal(outcomeText(refused('max_tokens is too large')), 'max_tokens is too large');
  assert.notEqual(outcomeText(refused('max_tokens is too large')), outcomeText(refused('no such model')));
  assert.equal(outcomeText(stream({ type: 'content_block_delta', index: 0, delta: { type: 'text_delta', text: 'Half an ans' } }, { type: 'error', error: { type: 'overloaded_error', message: 'Overloaded' } })), 'Half an ans\nOverloaded');
});

test('compares JSON and text', () => {
  assert.deepEqual(diffJson({ a: [1, { b: 2 }], c: 1 }, { a: [1, { b: 3 }, 4], c: 1 }).map((d) => d.path), ['a[1].b', 'a[2]']);
  assert.deepEqual(diffJson({ a: null }, {}), [{ path: 'a', before: null, after: undefined }]);
  assert.deepEqual(diffWords('the cat sat', 'the dog sat'), [{ kind: 'same', text: 'the ' }, { kind: 'del', text: 'cat' }, { kind: 'add', text: 'dog' }, { kind: 'same', text: ' sat' }]);
  assert.deepEqual(diffWords('it should reach you by Thursday. Bye', 'it is on its way. Bye').map((p) => p.kind), ['same', 'del', 'add', 'same']);
  for (const [a, b] of [['', ''], ['', 'x y'], ['x y', ''], ['a a b a', 'a b a a'], ['one  two\nthree', 'one two\nthree four']] as const) {
    const d = diffWords(a, b);
    assert.equal(d.filter((p) => p.kind !== 'add').map((p) => p.text).join(''), a);
    assert.equal(d.filter((p) => p.kind !== 'del').map((p) => p.text).join(''), b);
  }
});

test('finds the calls of two recordings that belong together', () => {
  const ask = (content: string, path = '/v1/messages') => call({ key: `${path} ${content}`, request: { method: 'POST', path, body: { model: 'm', max_tokens: 5, messages: [{ role: 'user', content }] } } });
  const [one, two, three] = [ask('one'), ask('two'), ask('three')];
  assert.deepEqual(alignCalls([one, two, three], [one, two, three]), [[0, 0], [1, 1], [2, 2]]);
  assert.deepEqual(alignCalls([one, two], [three, one, two]), [[undefined, 0], [0, 1], [1, 2]], 'a call added at the start');
  assert.deepEqual(alignCalls([one, two, three], [one, three]), [[0, 0], [1, undefined], [2, 1]], 'a call that is gone');
  assert.deepEqual(alignCalls([one, two], [ask('count', '/v1/count'), ask('one!'), two]), [[undefined, 0], [0, 1], [1, 2]], 'a changed call beside a new one');
  assert.deepEqual(alignCalls([one], [ask('one', '/v1/count')]), [[0, undefined], [undefined, 0]], 'another address is another call');
  assert.deepEqual(alignCalls([one, one, two], [one, two]), [[0, 0], [1, undefined], [2, 1]], 'the same question asked once less');
  assert.deepEqual(alignCalls([], [one]), [[undefined, 0]]);
  const many = Array.from({ length: 200 }, (_, i) => ask(`old ${i}`));
  assert.deepEqual(alignCalls(many, [one, ...many.slice(0, 150), two, ...many.slice(151)]).filter(([i, j]) => i !== undefined && j !== undefined && many[i] !== undefined && j - i !== 1), []);
});

test('writes costs so that small ones stay readable', () => {
  assert.deepEqual([0, 0.00000042, 0.000012, 0.0042, 0.996, 1.5, 12.5].map(money), ['$0', '$0.00000042', '$0.000012', '$0.0042', '$1.00', '$1.50', '$12.50']);
});

test('finds secrets even when they were streamed in pieces', () => {
  const delta = (text: string) => ({ type: 'content_block_delta', index: 0, delta: { type: 'text_delta', text } });
  const tape: Tape = { version: 1, calls: [
    call({ response: stream(delta('key: sk-ant-api0'), delta('3-abcdefghijklmnop')) }),
    call({ request: { method: 'POST', path: '/', body: { content: 'write to jo@company.com, not a@example.com' } } }),
    call({ request: { method: 'POST', path: '/', body: { content: 'a@example.com' } } }),
    call({ response: { status: 400, chunks: [] } }),
    call({ request: { method: 'POST', path: '/', body: { content: 'open the task-management-system-design doc' } } }),
  ] };
  assert.deepEqual(checkTape(tape).map((p) => [p.call, p.text.split(':')[0]]), [[1, 'looks like it contains a secret'], [2, 'contains an email address'], [4, 'recorded an error (HTTP 400)']]);
});

test('finds the keys of other providers', () => {
  const letters = 'aB3d'.repeat(20);
  for (const key of [`hf_${letters.slice(0, 34)}`, `gsk_${letters.slice(0, 52)}`, `xai-${letters}`, `glpat-${letters.slice(0, 20)}`]) {
    const tape: Tape = { version: 1, calls: [call({ request: { method: 'POST', path: '/', body: { content: `use ${key}` } } })] };
    assert.deepEqual(checkTape(tape).map((p) => p.text), [`looks like it contains a secret: ${key.slice(0, 7)}...`]);
  }
});

test('finds a secret or an address on a line of its own', () => {
  // In JSON the line break before it is written \n, and that n is not part of the word that follows.
  const content = 'my key:\nsk-ant-api03-abcdefghijklmnop\njo@company.com';
  const wanted = ['looks like it contains a secret: sk-ant-...', 'contains an email address: jo@company.com'];
  for (const c of [call({ request: { method: 'POST', path: '/', body: { content } } }), call({ response: { status: 200, contentType: 'application/json', chunks: [{ atMs: 0, text: JSON.stringify({ note: content }) }] } })]) {
    assert.deepEqual(checkTape({ version: 1, calls: [c] }).map((p) => p.text), wanted);
  }
});

test('does not take git addresses or image names for email addresses', () => {
  const said = (content: string) => checkTape({ version: 1, calls: [call({ request: { method: 'POST', path: '/', body: { content } } })] }).map((p) => p.text);
  for (const fine of ['git clone git@github.com:acme/app.git', 'origin git@git.acme.co.uk:team/app (fetch)', 'use logo@2x.png and icon@3x.webp', 'npm install react@19.3.0']) assert.deepEqual(said(fine), [], fine);
  for (const nobody of ['sam@shop.test', 'sam@mail.example.com', 'sam@shop.example, or her', 'write to sam@shop.invalid.']) assert.deepEqual(said(nobody), [], nobody);
  for (const real of ['sam@shop.testing.io', 'sam@my.example.company.com', 'sam@attest.com']) assert.equal(said(real).length, 1, real);
  assert.deepEqual(said('git@github.com:acme/app.git belongs to jo@company.com: ask her'), ['contains an email address: jo@company.com']);
  assert.deepEqual(said('write to git@acme.dev.'), ['contains an email address: git@acme.dev']);
});

test('checks a long run of letters, such as a silent sound, without getting stuck', () => {
  const started = performance.now();
  const body = { audio: `${'A'.repeat(1_000_000)} jo@company.com` };
  assert.deepEqual(checkTape({ version: 1, calls: [call({ request: { method: 'POST', path: '/', body } })] }).map((p) => p.text), ['contains an email address: jo@company.com']);
  assert.ok(performance.now() - started < 5000, `it took ${Math.round(performance.now() - started)} ms`);
});

test('names every secret and address in a call, not only the first', () => {
  const content = 'copy jo@company.com and sam@company.com, then jo@company.com again. Keys: sk-ant-api03-abcdefghijklmnop and ghp_abcdefghijklmnopqrstuvwxyz0123456789';
  const said = checkTape({ version: 1, calls: [call({ request: { method: 'POST', path: '/', body: { content } } })] }).map((p) => p.text);
  assert.deepEqual(said, ['looks like it contains 2 secrets: sk-ant-..., ghp_abc...', 'contains 2 email addresses: jo@company.com, sam@company.com']);
  const many = Array.from({ length: 7 }, (_, i) => `user${i}@company.com`).join(' ');
  assert.deepEqual(checkTape({ version: 1, calls: [call({ request: { method: 'POST', path: '/', body: { content: many } } })] }).map((p) => p.text), ['contains 7 email addresses: user0@company.com, user1@company.com, user2@company.com, user3@company.com and 3 more']);
});

test('refuses files that are not tapes, and unknown modes', () => {
  assert.throws(() => parseTape('{'), /not valid JSON/);
  assert.throws(() => parseTape('{"a":1}'), /not a Tapedeck tape/);
  assert.throws(() => parseTape('{"version":9,"calls":[]}'), /version 9/);
  for (const damaged of [null, { key: 'k' }, { request: {}, response: { status: 200 } }]) {
    assert.throws(() => parseTape(JSON.stringify({ version: 1, calls: [call(), damaged] }), 'a.tape.json'), /a\.tape\.json is damaged: call 2 has no complete request and response/);
  }
  assert.equal(parseTape(JSON.stringify({ version: 1, calls: [call()] })).calls.length, 1);
  assert.equal(defaultMode({ CI: 'true' }), 'replay');
  assert.equal(defaultMode({}), 'auto');
  for (const off of ['', '0', 'false', 'False']) assert.equal(defaultMode({ CI: off }), 'auto', `CI=${off} was taken for a CI run`);
  assert.throws(() => defaultMode({ TAPEDECK_MODE: 'reply' }), /Use auto/);
});

test('fault plans take their seed from the test, then from the environment', () => {
  assert.deepEqual(faultPlan('bad-day', {}), { scenario: 'bad-day' });
  assert.deepEqual(faultPlan('bad-day', { TAPEDECK_SEED: '12' }), { scenario: 'bad-day', seed: 12 });
  assert.deepEqual(faultPlan({ rules: [{ fault: 'cut' }], seed: 0 }, { TAPEDECK_SEED: '12' }), { rules: [{ fault: 'cut' }], seed: 0 });
  for (const bad of ['soon', '-1', '1.5', '1e99']) assert.throws(() => faultPlan('bad-day', { TAPEDECK_SEED: bad }), /TAPEDECK_SEED is ".*"\. Use a whole number from 0 up\./);
  assert.equal(repeatHint({ scenario: 'bad-day', seed: 7 }), 'Tapedeck injected faults (bad-day) with seed 7. Set TAPEDECK_SEED=7 to get the same ones again.');
  assert.equal(repeatHint({ seed: 7 }), 'Tapedeck injected faults with seed 7. Set TAPEDECK_SEED=7 to get the same ones again.');
});

test('a run with faults is told in a sentence or two', () => {
  const run = (over: Partial<Resilience>): Resilience => ({ run: 'r', tape: 't', seed: 1, finished: true, calls: 5, injected: 0, recovered: 0, waited: 0, gaveUp: 0, pending: 0, retries: 0, waitedMs: 0, faulted: [], ...over });
  const faulted = (n: number) => Array.from({ length: n }, (_, i) => ({ call: i + 1, fault: 'rate_limit' as const, outcome: 'recovered' as const, waitedMs: 0, attempts: [] }));
  assert.equal(describeResilience(run({})), 'No faults were injected into the 5 replayed calls.');
  assert.equal(describeResilience(run({ calls: 0 })), 'No calls were replayed, so no faults were injected.');
  assert.equal(describeResilience(run({ injected: 3, recovered: 2, retries: 3, waitedMs: 2040, faulted: faulted(2) })), '3 faults injected into 2 of 5 calls. The app recovered them all with 3 retries and 2.0 s of waiting.');
  assert.equal(describeResilience(run({ calls: 1, injected: 1, recovered: 1, retries: 1, waitedMs: 999.6, faulted: faulted(1) })), '1 fault injected into 1 of 1 call. The app recovered it with 1 retry and 1.0 s of waiting.');
  assert.equal(describeResilience(run({ injected: 6, recovered: 1, waited: 1, gaveUp: 1, pending: 1, retries: 4, waitedMs: 120, faulted: faulted(4) })), '6 faults injected into 4 of 5 calls. The app recovered 1 call with 4 retries and 120 ms of waiting. It sat through 1 slow response. It gave up on 1 call. 1 call has no answer yet.');
});

test('command line: check, show and diff', async () => {
  const dir = await fs.mkdtemp(path.join(os.tmpdir(), 'tapedeck-cli-'));
  const answer = (text: string) => call({ costUsd: 0.00000042, model: 'm\u001b[31m', request: { method: 'POST', path: '/v1/messages', body: { messages: [{ role: 'user', content: 'Q' }] } }, response: { status: 200, contentType: 'application/json', chunks: [{ atMs: 1, text: JSON.stringify({ content: [{ type: 'text', text }] }) }] } });
  await fs.writeFile(path.join(dir, 'a.tape.json'), JSON.stringify({ version: 1, calls: [answer('red car')] }));
  await fs.writeFile(path.join(dir, 'b.tape.json'), JSON.stringify({ version: 1, calls: [answer('blue car')] }));
  const run = (...args: string[]) => new Promise<{ code: number; out: string }>((resolve) => {
    execFile(process.execPath, [path.join(import.meta.dirname, '../src/cli.ts'), ...args], { cwd: dir, env: { ...process.env, NO_COLOR: '1' } }, (e, out, err) => resolve({ code: Number(e?.code ?? 0), out: out + err }));
  });
  const [check, show, same, diff, missing, noFolder, help] = await Promise.all([run('check', '.'), run('show', 'a.tape.json'), run('diff', 'a.tape.json', 'a.tape.json'), run('diff', 'a.tape.json', 'b.tape.json'), run('show', 'none'), run('check'), run()]);
  const [asked, mistyped] = await Promise.all([run('--help'), run('check', '--strict')]);
  assert.deepEqual([asked.code, mistyped.code], [0, 2]);
  assert.match(asked.out, /tapedeck-tools show <tape>/);
  assert.match(mistyped.out, /^Unknown option '--strict'[^\n]*\n$/);
  assert.deepEqual([check.code, show.code, same.code, diff.code, missing.code, noFolder.code, help.code], [0, 0, 0, 1, 2, 2, 2]);
  assert.equal(missing.out, 'There is no file or folder called none\n');
  assert.equal(noFolder.out, 'There is no file or folder called tapes\n');
  assert.match(check.out, /2 tapes checked, 0 problems/);
  assert.match(show.out, /red car/);
  assert.match(show.out, / {2}\$0\.00000042$/m, 'a tiny cost was rounded away');
  assert.ok(!show.out.includes('\u001b[31m'), 'terminal codes from a tape were printed');
  assert.match(diff.out, /\[-red-\]\{\+blue\+\} car/);
  // Tokens and the reason it stopped explain a cost and an answer that ends too early.
  const cut = { status: 200, contentType: 'application/json', chunks: [{ atMs: 1, text: '{"content":[{"type":"text","text":"Once upon"}],"stop_reason":"max_tokens"}' }] };
  await fs.writeFile(path.join(dir, 'u.tape.json'), JSON.stringify({ version: 1, calls: [call({ usage: { input: 200, output: 1500, cacheRead: 1000, cacheWrite5m: 34 }, response: cut }), call({ response: { status: 404, chunks: [] } })] }));
  const used = (await run('show', 'u.tape.json')).out;
  assert.match(used, /^Call 1 {2}\/v1\/messages\n {2}1,234 tokens in \(1,000 from cache\), 1,500 out, stopped because max tokens\n/);
  assert.match(used, /^Call 2 {2}\/v1\/messages\n {2}HTTP 404\n/m);
  await fs.rm(path.join(dir, 'u.tape.json'));
  // A call added at the start does not make the calls after it look changed.
  await fs.writeFile(path.join(dir, 'd.tape.json'), JSON.stringify({ version: 1, calls: [call({ key: 'new' }), answer('blue car')] }));
  const moved = await run('diff', 'a.tape.json', 'd.tape.json');
  assert.match(moved.out, /^Call 1 is only in d\.tape\.json\nCall 2, which was call 1\n {4}\[-red-\]\{\+blue\+\} car\n2 calls changed\n$/);
  await fs.rm(path.join(dir, 'd.tape.json'));
  // Whoever reads the output may stop early.
  await fs.writeFile(path.join(dir, 'long.tape.json'), JSON.stringify({ version: 1, calls: Array.from({ length: 5000 }, () => answer('word '.repeat(50))) }));
  for (const [args, wanted] of [[['show', 'long.tape.json'], 0], [['diff', 'long.tape.json', 'a.tape.json'], 1]] as const) {
    const reading = spawn(process.execPath, [path.join(import.meta.dirname, '../src/cli.ts'), ...args], { cwd: dir, stdio: ['ignore', 'pipe', 'pipe'] });
    let complaint = '';
    reading.stderr.on('data', (d: Buffer) => { complaint += d.toString(); });
    reading.stdout.once('data', () => reading.stdout.destroy());
    const [code] = await once(reading, 'close');
    assert.deepEqual([code, complaint], [wanted, ''], args[0]);
  }
  await fs.rm(path.join(dir, 'long.tape.json'));
  // Two recordings can differ in nothing but how the provider refused.
  const refused = (status: number, message: string) => call({ response: { status, contentType: 'application/json', chunks: [{ atMs: 1, text: JSON.stringify({ type: 'error', error: { type: 'invalid_request_error', message } }) }] } });
  await fs.writeFile(path.join(dir, 'e1.tape.json'), JSON.stringify({ version: 1, calls: [refused(400, 'max_tokens is too large')] }));
  await fs.writeFile(path.join(dir, 'e2.tape.json'), JSON.stringify({ version: 1, calls: [refused(404, 'no such model')] }));
  const errors = await run('diff', 'e1.tape.json', 'e2.tape.json');
  assert.equal(errors.code, 1);
  assert.match(errors.out, /Call 1\n {2}HTTP 400 became HTTP 404\n {4}\[-max_tokens is too large-\]\{\+no such model\+\}\n1 call changed/);
  await Promise.all(['e1', 'e2'].map((name) => fs.rm(path.join(dir, `${name}.tape.json`))));
  assert.equal((await run('show', '.')).out, `. is a folder. Name one tape in it, such as polite.tape.json\n`);
  await fs.mkdir(path.join(dir, 'empty'));
  const empty = await run('check', 'empty');
  assert.deepEqual([empty.code, empty.out], [2, 'There are no tapes in empty. Name the folder that holds them\n']);
  // A damaged tape is reported, and the tapes after it are still checked.
  await fs.writeFile(path.join(dir, 'a-broken.tape.json'), '{"version":1,"calls":[');
  await fs.writeFile(path.join(dir, 'c.tape.json'), JSON.stringify({ version: 1, calls: [call({ response: { status: 400, chunks: [] } })] }));
  const damaged = await run('check', '.');
  assert.equal(damaged.code, 1);
  assert.match(damaged.out, /problem {2}a-broken\.tape\.json is not valid JSON\n/);
  assert.match(damaged.out, /problem {2}c\.tape\.json, call 1: recorded an error \(HTTP 400\)\n4 tapes checked, 2 problems found\n$/);
  // A hook that runs before a commit names each file that changed. One named twice is checked once.
  const several = await run('check', 'a.tape.json', 'c.tape.json', './a.tape.json');
  assert.deepEqual([several.code, several.out], [1, 'problem  c.tape.json, call 1: recorded an error (HTTP 400)\n2 tapes checked, 1 problem found\n']);
  assert.deepEqual([(await run('check', 'a-broken.tape.json')).code, (await run('show', 'a-broken.tape.json')).out], [1, 'a-broken.tape.json is not valid JSON\n']);
  await fs.rm(dir, { recursive: true });
});
