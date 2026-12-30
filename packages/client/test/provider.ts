import http from 'node:http';
import { setTimeout as sleep } from 'node:timers/promises';

/** Stands in for Anthropic and OpenAI, using the shapes their documentation describes. */
export async function fakeProvider(): Promise<{ url: string; calls: () => number; close: () => void }> {
  let calls = 0;
  const server = http.createServer(async (req, res) => {
    calls++;
    let text = '';
    for await (const chunk of req) text += chunk;
    if (req.url === '/v1/audio/transcriptions') return void res.writeHead(200, { 'content-type': 'application/json' }).end(JSON.stringify({ text: `Heard ${calls}` }));
    const body = JSON.parse(text) as { stream?: boolean; model: string };
    const send = async (events: object[], named: boolean): Promise<void> => {
      res.writeHead(200, { 'content-type': 'text/event-stream' });
      for (const e of events) {
        res.write(`${named ? `event: ${(e as { type: string }).type}\n` : ''}data: ${JSON.stringify(e)}\n\n`);
        await sleep(25);
      }
      res.end(named ? '' : 'data: [DONE]\n\n');
    };
    if (req.url === '/v1/messages') {
      const usage = { input_tokens: 100, output_tokens: 1 };
      const message = { id: `msg_${calls}`, type: 'message', role: 'assistant', model: body.model, stop_reason: null, stop_sequence: null, content: [], usage };
      if (!body.stream) return void res.writeHead(200, { 'content-type': 'application/json' }).end(JSON.stringify({ ...message, stop_reason: 'end_turn', content: [{ type: 'text', text: `Answer ${calls}` }], usage: { input_tokens: 100, output_tokens: 20 } }));
      return await send([
        { type: 'message_start', message },
        { type: 'content_block_start', index: 0, content_block: { type: 'text', text: '' } },
        ...['Let me ', 'check the ', 'weather in Orl\u00e9ans.'].map((t) => ({ type: 'content_block_delta', index: 0, delta: { type: 'text_delta', text: t } })),
        { type: 'content_block_stop', index: 0 },
        { type: 'content_block_start', index: 1, content_block: { type: 'tool_use', id: 'tool_1', name: 'get_weather', input: {} } },
        ...['{"city":', ' "Orl\u00e9ans"}'].map((t) => ({ type: 'content_block_delta', index: 1, delta: { type: 'input_json_delta', partial_json: t } })),
        { type: 'content_block_stop', index: 1 },
        { type: 'message_delta', delta: { stop_reason: 'tool_use', stop_sequence: null }, usage: { output_tokens: 30 } },
        { type: 'message_stop' },
      ], true);
    }
    const base = { id: `chat_${calls}`, object: 'chat.completion.chunk', created: 1, model: body.model };
    await send([
      ...['Hello', ' there'].map((content) => ({ ...base, choices: [{ index: 0, delta: { role: 'assistant', content }, finish_reason: null }] })),
      { ...base, choices: [{ index: 0, delta: {}, finish_reason: 'stop' }], usage: { prompt_tokens: 9, completion_tokens: 2, total_tokens: 11 } },
    ], false);
  });
  await new Promise<void>((resolve) => server.listen(0, '127.0.0.1', resolve));
  return { url: `http://127.0.0.1:${(server.address() as { port: number }).port}`, calls: () => calls, close: () => { server.closeAllConnections(); server.close(); } };
}
