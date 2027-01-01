import { bodyText, isObject, type Json, type TapeRequest, type TapeResponse } from './tape.ts';

/**
 * Providers describe a conversation in different shapes. A transcript is one shape for all of
 * them, so tapes can be shown, compared and checked without knowing which provider was used.
 */
export interface Part { kind: 'text' | 'thinking' | 'tool_call' | 'tool_result' | 'other'; text: string; name?: string; /** A picture that is on the tape, as a data: address. */ image?: string }
export interface Turn { role: string; parts: Part[] }
export interface Answer { turn: Turn; stopReason: string | null; error: string | null }
export interface Conversation { system: string; turns: Turn[]; tools: string[]; settings: Record<string, Json> }

const str = (v: Json | undefined): string => (typeof v === 'string' ? v : v === undefined || v === null ? '' : JSON.stringify(v));
const pretty = (v: Json | undefined): string => {
  if (typeof v !== 'string') return v === undefined ? '' : JSON.stringify(v, null, 2);
  try { return JSON.stringify(JSON.parse(v), null, 2); } catch { return v; }
};
const list = (v: Json | undefined): Json[] => (Array.isArray(v) ? v : []);

function part(block: Json): Part {
  if (typeof block === 'string') return { kind: 'text', text: block };
  if (!isObject(block)) return { kind: 'other', text: str(block) };
  switch (block.type) {
    case 'text': case 'input_text': case 'output_text': return { kind: 'text', text: str(block.text) };
    case 'refusal': return { kind: 'text', text: str(block.refusal) };
    case 'thinking': return { kind: 'thinking', text: str(block.thinking) || '(hidden by the provider)' };
    case 'redacted_thinking': return { kind: 'thinking', text: '(hidden by the provider)' };
    case 'tool_use': case 'server_tool_use': case 'mcp_tool_use': return { kind: 'tool_call', name: str(block.name), text: pretty(block.input) };
    case 'tool_result': return { kind: 'tool_result', text: resultText(block.content) };
    case 'image': case 'image_url': case 'input_image': return picture(block);
    case 'input_audio': {
      const sound = isObject(block.input_audio) ? block.input_audio : {};
      return { kind: 'other', name: 'sound', text: `(${str(sound.format) || 'sound'}, ${size(str(sound.data))})` };
    }
    case 'output_audio': return { kind: 'text', text: str(block.transcript) };
    case 'document': case 'file': case 'input_file': return file(block);
    default:
      // Tools the provider runs itself, such as web_search_tool_result.
      if (str(block.type).endsWith('_tool_result')) return { kind: 'tool_result', name: str(block.type).slice(0, -'_tool_result'.length), text: resultText(block.content) };
      return { kind: 'other', name: str(block.type), text: `(${str(block.type) || 'unknown'} content)` };
  }
}

/** Each format says in its own way where a picture is. Only those on the tape are shown: loading one from its address would tell that website. */
function picture(block: { [key: string]: Json }): Part {
  const source = isObject(block.source) ? block.source : {};
  const address = source.type === 'base64' ? `data:${str(source.media_type)};base64,${str(source.data)}` : str(source.url) || str(isObject(block.image_url) ? block.image_url.url : block.image_url);
  const [, kind, data] = /^data:(image\/(?:png|jpeg|gif|webp));base64,(.*)$/s.exec(address) ?? [];
  if (kind && data) return { kind: 'other', name: 'image', text: `(${kind}, ${size(data)})`, image: address };
  return { kind: 'other', name: 'image', text: /^https?:/.test(address) ? `(image at ${address})` : '(image content)' };
}

const size = (base64: string): string => `${Math.max(1, Math.round((base64.length * 3) / 4 / 1024))} KB`;

/** A document, such as a PDF: its name, and its text if it is on the tape as text. */
function file(block: { [key: string]: Json }): Part {
  const source = isObject(block.source) ? block.source : {};
  const about = isObject(block.file) ? block.file : block; // OpenAI's chat format has the fields one level down
  const [, kind, data] = /^data:([^;,]*);base64,(.*)$/s.exec(str(about.file_data)) ?? [];
  const title = str(block.title) || str(about.filename);
  const where = str(source.url) || str(about.file_url) || str(source.file_id) || str(about.file_id);
  let text = '(document)';
  if (source.type === 'text') text = str(source.data);
  else if (source.type === 'content') text = content(source.content).map((p) => p.text).join('\n');
  else if (source.type === 'base64') text = `(${str(source.media_type)}, ${size(str(source.data))})`;
  else if (data) text = `(${kind}, ${size(data)})`;
  else if (where) text = `(document at ${where})`;
  return { kind: 'other', name: 'document', text: [title, text].filter(Boolean).join('\n') };
}

const content = (v: Json | undefined): Part[] => (typeof v === 'string' ? (v ? [{ kind: 'text', text: v }] : []) : list(v).map(part));

/** What a tool gave back: text, or search results, or fields such as the output and the exit code of a program. */
const resultText = (v: Json | undefined): string => {
  if (isObject(v)) return fields(v, ['type']);
  return list(v).some((r) => isObject(r) && typeof r.url === 'string')
    ? list(v).map((r) => (isObject(r) ? [str(r.title), str(r.url)].filter(Boolean).join('\n') : str(r))).join('\n\n')
    : content(v).map((p) => p.text).join('\n');
};
const FEW_NUMBERS = 8;

/** The fields of something the transcript has no shape for. Pictures and embeddings inside it are only named, since they run to megabytes. */
const fields = (v: Json, leaveOut: string[] = []): string =>
  JSON.stringify(v, (key, value: unknown) => (leaveOut.includes(key) || value === null ? undefined : withoutData(value)), 2);

const withoutData = (value: unknown): unknown => {
  if (Array.isArray(value) && value.length > FEW_NUMBERS && value.every((n) => typeof n === 'number')) return `(${value.slice(0, 3).join(', ')} and ${value.length - 3} more numbers)`;
  if (typeof value !== 'string') return value;
  if (value.length > 2000 && /^[A-Za-z0-9+/=_-]+$/.test(value)) return `(${value.length} characters)`;
  return value.startsWith('data:') ? `(${value.slice(5, value.search(/[;,]/))}, ${value.length} characters)` : value;
};

/** The same value with every picture, sound and embedding in it only named, for showing what changed in a request. */
export function nameData(v: Json | undefined): Json | undefined {
  const named = withoutData(v) as Json | undefined;
  if (Array.isArray(named)) return named.map((item) => nameData(item)!);
  return isObject(named) ? Object.fromEntries(Object.entries(named).map(([key, item]) => [key, nameData(item)!])) : named;
}

/** What went back to the model from a tool that the app ran for OpenAI. */
const outputText = (v: Json | undefined): string => {
  if (typeof v === 'string' || v === undefined || v === null) return str(v);
  return Array.isArray(v) && v.every((b) => isObject(b) && str(b.type).startsWith('input_')) ? resultText(v) : fields(v);
};

const toolCalls = (v: Json | undefined): Part[] => list(v).filter(isObject).map((call) => {
  if (isObject(call.custom)) return { kind: 'tool_call', name: str(call.custom.name), text: str(call.custom.input) }; // takes text, not fields
  const f = isObject(call.function) ? call.function : {};
  return { kind: 'tool_call', name: str(f.name), text: pretty(f.arguments) };
});

// The last one is a whole picture, made by image_generation_call.
const ABOUT_THE_ITEM = new Set(['id', 'call_id', 'type', 'status', 'result']);

/** Items of the OpenAI Responses format: messages, function calls and their results. */
function item(v: Json): Turn | null {
  if (!isObject(v)) return null;
  switch (v.type) {
    case 'function_call': return { role: 'assistant', parts: [{ kind: 'tool_call', name: str(v.name), text: pretty(v.arguments) }] };
    case 'custom_tool_call': return { role: 'assistant', parts: [{ kind: 'tool_call', name: str(v.name), text: str(v.input) }] };
    case 'mcp_call': {
      const result = str(v.output) || str(v.error);
      return { role: 'assistant', parts: [{ kind: 'tool_call', name: str(v.name), text: pretty(v.arguments) }, ...(result ? [{ kind: 'tool_result' as const, text: result }] : [])] };
    }
    case 'reasoning': return { role: 'assistant', parts: list(v.summary).map((s) => ({ kind: 'thinking', text: isObject(s) ? str(s.text) : '' })) };
    default:
      // Tools the provider runs itself, such as web_search_call. Each has fields of its own.
      if (str(v.type).endsWith('_call')) return { role: 'assistant', parts: [{ kind: 'tool_call', name: str(v.type).slice(0, -'_call'.length), text: fields(Object.fromEntries(Object.entries(v).filter(([key]) => !ABOUT_THE_ITEM.has(key)))) }] };
      if (str(v.type).endsWith('_call_output')) return { role: 'tool', parts: [{ kind: 'tool_result', text: outputText(v.output) }] };
      return { role: str(v.role) || 'assistant', parts: content(v.content) };
  }
}

const SHOWN_ELSEWHERE = new Set(['messages', 'input', 'prompt', 'system', 'instructions', 'tools', 'model', 'stream']);

/** An upload, field by field. A file is only named: what is on the tape of a sound or a picture is not its text. */
function form(body: string): string {
  const lines = body.split(/--tapedeck-form-boundary(?:--)?\r?\n?/).flatMap((field) => {
    const [, head, value] = /^(.*?)\r?\n\r?\n(.*?)(?:\r?\n)?$/s.exec(field) ?? [];
    if (head === undefined) return [];
    const [name, filename, kind] = [/\bname="([^"]*)"/, /\bfilename="([^"]*)"/, /^content-type: *([^\r\n]*)/im].map((rule) => rule.exec(head)?.[1]);
    return [`${name ?? 'field'}: ${filename === undefined ? value : `${filename || 'a file'}${kind ? ` (${kind})` : ''}`}`];
  });
  return lines.join('\n') || body;
}

export function readRequest(request: TapeRequest): Conversation {
  const body = isObject(request.body) ? request.body : {};
  const conversation: Conversation = {
    system: content(body.system ?? body.instructions).map((p) => p.text).join('\n'),
    turns: [],
    tools: list(body.tools).filter(isObject).map((t) => str(t.name ?? (isObject(t.function) ? t.function.name : isObject(t.custom) ? t.custom.name : t.type))),
    settings: Object.fromEntries(Object.entries(body).filter(([key]) => !SHOWN_ELSEWHERE.has(key))),
  };
  if (typeof request.body === 'string') conversation.turns.push({ role: 'user', parts: content(form(request.body)) });
  if (typeof body.input === 'string') conversation.turns.push({ role: 'user', parts: content(body.input) });
  // The older format that only continues a text, which many servers for open models still take.
  const prompts = typeof body.prompt === 'string' ? [body.prompt] : list(body.prompt).filter((p) => typeof p === 'string');
  for (const text of prompts) conversation.turns.push({ role: 'user', parts: content(text) });
  for (const v of list(body.input)) { const turn = item(v); if (turn) conversation.turns.push(turn); }
  for (const m of list(body.messages).filter(isObject)) {
    const parts = m.role === 'tool' ? [{ kind: 'tool_result' as const, text: content(m.content).map((p) => p.text).join('\n') }] : [...content(m.content), ...toolCalls(m.tool_calls)];
    if (m.role === 'system' || m.role === 'developer') conversation.system = [conversation.system, ...parts.map((p) => p.text)].filter(Boolean).join('\n');
    else conversation.turns.push({ role: str(m.role), parts });
  }
  return conversation;
}

/** Splits a stream into its JSON events. An unfinished event at the end is left out. */
export function* events(text: string): Generator<{ [key: string]: Json }> {
  const whole = text.replaceAll('\r\n', '\n');
  for (const block of whole.slice(0, whole.lastIndexOf('\n\n') + 1).split('\n\n')) {
    const data = block.split('\n').filter((l) => l.startsWith('data:')).map((l) => l.slice(5).trimStart()).join('\n');
    if (!data || data === '[DONE]') continue;
    try { const value = JSON.parse(data) as Json; if (isObject(value)) yield value; } catch { /* not JSON, so not ours to read */ }
  }
}

const errorOf = (v: Json | undefined): string | null => (isObject(v) ? str(v.message) || str(v.type) : str(v)) || null;

/** How an OpenAI response ended. One that was cut short says why, which is worth more than "incomplete". */
const endOf = (response: { [key: string]: Json }): string | null =>
  (isObject(response.incomplete_details) ? str(response.incomplete_details.reason) : '') || str(response.status) || null;

/** An app can ask for several answers to one question. They are told apart by a line before each. */
const numbered = (answers: Part[][]): Part[] =>
  answers.length < 2 ? answers.flat() : answers.flatMap((parts, i) => [{ kind: 'other', text: `(answer ${i + 1} of ${answers.length})` }, ...parts]);

function readWhole(body: { [key: string]: Json }): Answer {
  const choices = list(body.choices).filter(isObject);
  if (choices.length > 0) {
    const answers = choices.map(({ message, text }) => {
      const m = isObject(message) ? message : {};
      return [...content(text), ...content(m.content), ...content(isObject(m.audio) ? m.audio.transcript : undefined), ...content(m.refusal), ...toolCalls(m.tool_calls)];
    });
    return { turn: { role: 'assistant', parts: numbered(answers) }, stopReason: str(choices[0]!.finish_reason) || null, error: errorOf(body.error) };
  }
  if (Array.isArray(body.output)) {
    return { turn: { role: 'assistant', parts: body.output.flatMap((v) => item(v)?.parts ?? []) }, stopReason: endOf(body), error: errorOf(body.error) };
  }
  const error = errorOf(body.error);
  // Not a conversation: a list of models, a count of tokens, embeddings. Shown as it is, or nobody would see what came back.
  if (body.content === undefined && !error) return { turn: { role: 'assistant', parts: [{ kind: 'other', text: fields(body) }] }, stopReason: null, error };
  return { turn: { role: 'assistant', parts: content(body.content) }, stopReason: str(body.stop_reason) || null, error };
}

function readStream(text: string): Answer {
  // Pieces of several blocks can arrive mixed together, so each is collected under its own key.
  let blocks = new Map<string, Part>();
  // So can pieces of several answers, when the app asked for more than one.
  const answers = new Map([[0, blocks]]);
  let stopReason: string | null = null;
  let error: string | null = null;
  const grow = (key: string, kind: Part['kind'], more: string, name?: string): void => {
    const p = blocks.get(key) ?? { kind, text: '' };
    p.text += more;
    if (name) p.name = name;
    blocks.set(key, p);
  };
  for (const e of events(text)) {
    if (e.error) error = errorOf(e.error);
    // Anthropic Messages
    if (e.type === 'content_block_start' && isObject(e.content_block)) {
      const b = e.content_block;
      const p = part(b);
      const empty = b.type === 'thinking' || b.type === 'tool_use' || b.type === 'server_tool_use' || b.type === 'mcp_tool_use';
      blocks.set(`b${str(e.index)}`, empty ? { ...p, text: '' } : p);
    } else if (e.type === 'content_block_delta' && isObject(e.delta)) {
      const d = e.delta;
      const kind = d.type === 'thinking_delta' ? 'thinking' : d.type === 'input_json_delta' ? 'tool_call' : 'text';
      const more = d.text ?? d.thinking ?? d.partial_json;
      if (typeof more === 'string') grow(`b${str(e.index)}`, kind, more);
    } else if (e.type === 'message_delta' && isObject(e.delta)) {
      stopReason = str(e.delta.stop_reason) || stopReason;
    } else if (e.type === 'response.output_text.delta' || e.type === 'response.output_audio_transcript.delta') { // OpenAI Responses
      grow(`o${str(e.output_index)}.${str(e.content_index)}`, 'text', str(e.delta));
    } else if (e.type === 'response.output_item.added' && isObject(e.item) && e.item.type === 'function_call') {
      grow(`o${str(e.output_index)}`, 'tool_call', '', str(e.item.name));
    } else if (e.type === 'response.output_item.done' && isObject(e.item) && str(e.item.type).endsWith('_call') && e.item.type !== 'function_call') {
      // Complete only here: what a tool of the provider was asked is not in the pieces before.
      item(e.item)?.parts.forEach((p, n) => blocks.set(`o${str(e.output_index)}.c${n}`, p));
    } else if (e.type === 'response.function_call_arguments.delta') {
      grow(`o${str(e.output_index)}`, 'tool_call', str(e.delta));
    } else if (e.type === 'response.refusal.delta') {
      grow(`o${str(e.output_index)}.${str(e.content_index)}`, 'text', str(e.delta));
    } else if (e.type === 'response.reasoning_summary_text.delta') {
      grow(`o${str(e.output_index)}.s${str(e.summary_index)}`, 'thinking', str(e.delta));
    } else if ((e.type === 'response.completed' || e.type === 'response.incomplete' || e.type === 'response.failed') && isObject(e.response)) {
      stopReason = endOf(e.response);
      error = errorOf(e.response.error) ?? error;
    }
    for (const choice of list(e.choices).filter(isObject)) { // OpenAI Chat Completions
      const index = typeof choice.index === 'number' ? choice.index : 0;
      blocks = answers.get(index) ?? new Map<string, Part>();
      answers.set(index, blocks);
      if (index === 0) stopReason = str(choice.finish_reason) || stopReason;
      if (typeof choice.text === 'string' && choice.text) grow('text', 'text', choice.text);
      const d = isObject(choice.delta) ? choice.delta : {};
      if (typeof d.content === 'string' && d.content) grow('text', 'text', d.content);
      // A spoken answer comes with its words, which are all that can be read of it.
      if (isObject(d.audio) && typeof d.audio.transcript === 'string') grow('spoken', 'text', d.audio.transcript);
      if (typeof d.refusal === 'string' && d.refusal) grow('refusal', 'text', d.refusal);
      for (const c of list(d.tool_calls).filter(isObject)) {
        const f = isObject(c.function) ? c.function : isObject(c.custom) ? c.custom : {};
        grow(`t${str(c.index)}`, 'tool_call', str(f.arguments ?? f.input), str(f.name));
      }
    }
  }
  const parts = numbered([...answers].sort(([a], [b]) => a - b).map(([, answer]) => [...answer.values()].map((p) => {
    if (p.kind === 'tool_call') return { ...p, text: pretty(p.text) };
    return p.kind === 'thinking' && !p.text ? { ...p, text: '(hidden by the provider)' } : p;
  })));
  return { turn: { role: 'assistant', parts }, stopReason, error };
}

/** The model's answer, or as much of it as had arrived by `untilMs`. */
export function readResponse(response: TapeResponse, untilMs = Infinity): Answer {
  const text = bodyText(response, untilMs);
  if (response.contentType?.startsWith('text/event-stream')) return readStream(text);
  if (!text) return { turn: { role: 'assistant', parts: [] }, stopReason: null, error: null };
  try {
    const body = JSON.parse(text) as Json;
    if (isObject(body)) return readWhole(body);
  } catch { /* shown as it is */ }
  return { turn: { role: 'assistant', parts: [{ kind: 'other', text }] }, stopReason: null, error: null };
}

export const answerText = (response: TapeResponse): string =>
  readResponse(response).turn.parts.map((p) => (p.kind === 'tool_call' ? `${p.name ?? 'tool'}(${p.text})` : p.text)).join('\n');

/** What the app got back: the answer, and the error if the provider sent one. An error alone has no answer text. */
export const outcomeText = (response: TapeResponse): string =>
  [answerText(response), readResponse(response).error ?? ''].filter(Boolean).join('\n');
