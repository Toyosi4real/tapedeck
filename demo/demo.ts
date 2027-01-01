/** Shows Tapedeck with a made-up provider: no account, no network, no cost. Run `npm run demo`. */
import { spawn } from 'node:child_process';
import { mkdtemp } from 'node:fs/promises';
import http from 'node:http';
import os from 'node:os';
import path from 'node:path';
import { setTimeout as sleep } from 'node:timers/promises';

type Block = { type: 'text'; text: string } | { type: 'tool_use'; name: string; input: object };
interface Script { ask: string; blocks: Block[]; tokens: [number, number]; pauseAt?: number }

const SCRIPTS: Script[] = [
  { ask: 'Where is order 1042?', tokens: [812, 96], blocks: [{ type: 'text', text: 'Let me look that order up for you.' }, { type: 'tool_use', name: 'find_order', input: { order_id: 1042, include_shipping: true } }] },
  { ask: 'Write a short apology for a late parcel.', tokens: [240, 88], pauseAt: 9, blocks: [{ type: 'text', text: 'Hi Sam,\n\nWe are sorry that your parcel is late. It left our warehouse on Monday and should reach you by Thursday. We have refunded your delivery fee.\n\nThank you for your patience.' }] },
  { ask: 'Write a short apology for a late parcel. Do not promise a date.', tokens: [247, 81], blocks: [{ type: 'text', text: 'Hi Sam,\n\nWe are sorry that your parcel is late. It left our warehouse on Monday and is on its way. We have refunded your delivery fee.\n\nThank you for your patience.' }] },
];
const request = (ask: string, model: string) => ({
  model, max_tokens: 400, stream: true, system: 'You help customers of a small online shop. Be brief and kind.',
  tools: [{ name: 'find_order', description: 'Look up an order', input_schema: { type: 'object', properties: { order_id: { type: 'integer' } } } }],
  messages: [{ role: 'user', content: ask }],
});

const provider = http.createServer(async (req, res) => {
  let text = '';
  for await (const chunk of req) text += chunk;
  const body = JSON.parse(text) as ReturnType<typeof request>;
  const script = SCRIPTS.find((s) => s.ask === body.messages[0]!.content)!;
  res.writeHead(200, { 'content-type': 'text/event-stream' });
  const send = (e: { type: string } & Record<string, unknown>): void => { res.write(`event: ${e.type}\ndata: ${JSON.stringify(e)}\n\n`); };
  await sleep(350);
  send({ type: 'message_start', message: { id: 'msg_demo', type: 'message', role: 'assistant', model: body.model, content: [], usage: { input_tokens: script.tokens[0], output_tokens: 1 } } });
  let n = 0;
  for (const [index, b] of script.blocks.entries()) {
    send({ type: 'content_block_start', index, content_block: b.type === 'text' ? { type: 'text', text: '' } : { type: 'tool_use', id: 'tool_demo', name: b.name, input: {} } });
    for (const piece of (b.type === 'text' ? b.text : JSON.stringify(b.input)).match(/\S+\s*/g) ?? []) {
      await sleep(++n === script.pauseAt ? 700 : 25 + ((n * 37) % 50));
      send({ type: 'content_block_delta', index, delta: b.type === 'text' ? { type: 'text_delta', text: piece } : { type: 'input_json_delta', partial_json: piece } });
    }
    send({ type: 'content_block_stop', index });
  }
  send({ type: 'message_delta', delta: { stop_reason: script.blocks.at(-1)!.type === 'tool_use' ? 'tool_use' : 'end_turn' }, usage: { output_tokens: script.tokens[1] } });
  send({ type: 'message_stop' });
  res.end();
});
await new Promise<void>((resolve) => provider.listen(0, '127.0.0.1', resolve));

const port = Number(process.env.PORT ?? 4141);
const tapes = await mkdtemp(path.join(os.tmpdir(), 'tapedeck-demo-'));
const deck = spawn(path.join(import.meta.dirname, '../bin/tapedeck'), ['--port', String(port), '--tapes', tapes, '--tape', 'support-bot', '--budget', '0.015', '--upstream', `anthropic=http://127.0.0.1:${(provider.address() as { port: number }).port}`], { stdio: ['ignore', 'ignore', 'inherit'] });
deck.once('error', (error: NodeJS.ErrnoException) => {
  console.error(error.code === 'ENOENT' ? 'The proxy is not built yet. Run npm run build first.' : error.message);
  process.exit(1);
});
deck.once('exit', (code) => process.exit(code ?? 0));
for (const signal of ['SIGINT', 'SIGTERM'] as const) process.on(signal, () => deck.kill('SIGTERM'));

const base = `http://localhost:${port}`;
for (let i = 0; i < 50 && !(await fetch(`${base}/_tapedeck/state`).then((r) => r.ok, () => false)); i++) await sleep(100);
const ask = async (script: Script, model = 'claude-sonnet-5-6'): Promise<void> => {
  await (await fetch(`${base}/anthropic/v1/messages`, { method: 'POST', headers: { 'content-type': 'application/json' }, body: JSON.stringify(request(script.ask, model)) })).text();
};
for (const s of SCRIPTS) await ask(s);
for (const s of SCRIPTS) await ask(s); // the same again, now replayed
await ask(SCRIPTS[0]!, 'claude-opus-5-6'); // could cost more than what is left of the limit

// The same questions on a bad day. Faults are injected into the replays, and this small app
// retries the way a careful one would. None of it reaches the provider.
const rehearse = async (script: Script, faults: object, tries: number): Promise<void> => {
  const post = (url: string, body: object): Promise<Response> => fetch(url, { method: 'POST', headers: { 'content-type': 'application/json' }, body: JSON.stringify(body) });
  const session = await (await post(`${base}/_tapedeck/sessions`, { tape: 'support-bot', mode: 'replay', faults })).json() as { id: string; urls: Record<string, string> };
  for (let attempt = 1; attempt <= tries; attempt++) {
    const response = await post(`${session.urls.anthropic}/v1/messages`, request(script.ask, 'claude-sonnet-5-6'));
    if (await response.text().then(() => response.ok, () => false)) break;
    if (attempt < tries) await sleep(Number(response.headers.get('retry-after') ?? 0.4) * 1000);
  }
  await post(`${base}/_tapedeck/sessions/${session.id}/finish`, { ok: true });
};
await rehearse(SCRIPTS[0]!, { scenario: 'rate-limit', seed: 7 }, 4);
await rehearse(SCRIPTS[1]!, { scenario: 'cut-stream', seed: 7 }, 3);
await rehearse(SCRIPTS[2]!, { scenario: 'outage', seed: 7 }, 3);
console.log(`Open ${base} to look around. Press Ctrl+C to stop.`);
