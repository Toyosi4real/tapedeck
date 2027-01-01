#!/usr/bin/env node
import { glob, readFile, stat } from 'node:fs/promises';
import path from 'node:path';
import { parseArgs, styleText } from 'node:util';
import { alignCalls } from './align.ts';
import { checkTape } from './check.ts';
import { diffJson, diffWords } from './diff.ts';
import { money } from './money.ts';
import { parseTape, type Call, type Tape } from './tape.ts';
import { nameData, outcomeText, readRequest, readResponse } from './transcript.ts';

const HELP = `Work with Tapedeck tapes.

  tapedeck-tools check [folder or tape ...]   look for secrets, email addresses and recorded errors
  tapedeck-tools show <tape>                  print the conversations on a tape
  tapedeck-tools diff <old> <new>             compare two recordings of the same test
`;

// Node's own message for a missing file names a system call, which does not help someone who mistyped a path.
const existing = <T>(reading: Promise<T>, file: string): Promise<T> => reading.catch((error: NodeJS.ErrnoException) => {
  if (error.code === 'EISDIR') throw new Error(`${file} is a folder. Name one tape in it, such as ${path.join(file, 'polite.tape.json')}`);
  throw error.code === 'ENOENT' ? new Error(`There is no file or folder called ${file}`) : error;
});
const load = async (file: string): Promise<Tape> => parseTape(await existing(readFile(file, 'utf8'), file), file);
// A tape can contain anything, including codes that would control the terminal.
const clean = (s: string): string => s.replace(/[\u0000-\u0008\u000b-\u001f\u007f-\u009f]/g, '');
const print = (s = ''): void => { process.stdout.write(`${s}\n`); };
const indent = (s: string): string => clean(s).split('\n').map((l) => `    ${l}`).join('\n');

async function tapesIn(target: string): Promise<string[]> {
  if (!(await existing(stat(target), target)).isDirectory()) return [target];
  const files = (await Array.fromAsync(glob('**/*.tape.json', { cwd: target }))).sort().map((f) => path.join(target, f));
  // Passing would tell a build that points at the wrong folder that its tapes are clean.
  if (files.length === 0) throw new Error(`There are no tapes in ${target}. Name the folder that holds them`);
  return files;
}

async function check(targets: string[]): Promise<number> {
  const files = [...new Set((await Promise.all(targets.map(tapesIn))).flat().map((f) => path.normalize(f)))];
  let found = 0;
  for (const file of files) {
    // One tape that cannot be read is a problem like any other, and the rest are still checked.
    const tape = await load(file).catch((error: Error) => error);
    if (tape instanceof Error) { found++; print(`${styleText('red', 'problem')}  ${clean(tape.message)}`); continue; }
    const problems = checkTape(tape);
    found += problems.length;
    for (const p of problems) print(`${styleText('red', 'problem')}  ${file}, call ${p.call}: ${clean(p.text)}`);
  }
  print(`${files.length} tape${files.length === 1 ? '' : 's'} checked, ${found} problem${found === 1 ? '' : 's'} found`);
  return found > 0 ? 1 : 0;
}

/** What a call used and how it ended, as far as the tape tells. */
function facts({ usage, response }: Call, stopReason: string | null): string {
  const n = (tokens: number): string => tokens.toLocaleString('en');
  const said: string[] = [];
  if (response.status >= 400) said.push(`HTTP ${response.status}`);
  if (usage) {
    const cached = usage.cacheRead ? ` (${n(usage.cacheRead)} from cache)` : '';
    said.push(`${n(usage.input + (usage.cacheRead ?? 0) + (usage.cacheWrite5m ?? 0) + (usage.cacheWrite1h ?? 0))} tokens in${cached}, ${n(usage.output)} out`);
  }
  if (stopReason) said.push(`stopped because ${clean(stopReason).replaceAll('_', ' ')}`);
  return said.join(', ');
}

async function show(file: string): Promise<number> {
  for (const [i, call] of (await load(file)).calls.entries()) {
    const { system, turns } = readRequest(call.request);
    const answer = readResponse(call.response);
    print(styleText('bold', `Call ${i + 1}  ${clean(call.model ?? call.request.path)}`) + (call.costUsd === undefined ? '' : `  ${money(call.costUsd)}`));
    const about = facts(call, answer.stopReason);
    if (about) print(`  ${about}`);
    if (system) print(`  system\n${indent(system)}`);
    for (const turn of [...turns, answer.turn]) for (const p of turn.parts) print(`  ${clean(turn.role)}${p.kind === 'text' ? '' : ` (${p.kind.replace('_', ' ')}${p.name ? ` ${clean(p.name)}` : ''})`}\n${indent(p.text)}`);
    if (answer.error) print(styleText('red', `  error\n${indent(answer.error)}`));
    print();
  }
  return 0;
}

async function diff(oldFile: string, newFile: string): Promise<number> {
  const [a, b] = [await load(oldFile), await load(newFile)];
  let changed = 0;
  for (const [i, j] of alignCalls(a.calls, b.calls)) {
    if (i === undefined || j === undefined) { changed++; print(`Call ${(i ?? j)! + 1} is only in ${i === undefined ? newFile : oldFile}`); continue; }
    const [x, y] = [a.calls[i]!, b.calls[j]!];
    const request = diffJson(x.request as never, y.request as never);
    // An answer that is an error has no text, so the error itself is what gets compared.
    const [before, after] = [outcomeText(x.response), outcomeText(y.response)];
    if (request.length === 0 && before === after && x.response.status === y.response.status) continue;
    changed++;
    print(styleText('bold', `Call ${j + 1}`) + (i === j ? '' : `, which was call ${i + 1}`));
    if (x.response.status !== y.response.status) print(`  HTTP ${x.response.status} became HTTP ${y.response.status}`);
    for (const c of request) print(`  ${clean(c.path)}\n${styleText('red', `  - ${clean(JSON.stringify(nameData(c.before)) ?? '(missing)')}`)}\n${styleText('green', `  + ${clean(JSON.stringify(nameData(c.after)) ?? '(missing)')}`)}`);
    if (before !== after) print(indent(diffWords(before, after).map((p) => (p.kind === 'same' ? p.text : p.kind === 'del' ? `[-${p.text}-]` : `{+${p.text}+}`)).join('')));
  }
  print(changed ? `${changed} call${changed === 1 ? '' : 's'} changed` : 'No differences');
  return changed ? 1 : 0;
}

// Piped into a program that stops reading, such as head, which is no reason for a stack trace. The
// work goes on without an audience, because its exit code still has to be right.
process.stdout.on('error', (error: NodeJS.ErrnoException) => { if (error.code !== 'EPIPE') throw error; });

try {
  // Inside the try, so an option that does not exist is answered in a line and not with a stack trace.
  const { positionals: [command, ...rest], values } = parseArgs({ allowPositionals: true, options: { help: { type: 'boolean', short: 'h' } } });
  if (command === 'check') process.exitCode = await check(rest.length ? rest : ['tapes']);
  else if (command === 'show' && rest.length === 1) process.exitCode = await show(rest[0]!);
  else if (command === 'diff' && rest.length === 2) process.exitCode = await diff(rest[0]!, rest[1]!);
  else { print(HELP); process.exitCode = values.help ? 0 : 2; }
} catch (error) {
  process.stderr.write(`${(error as Error).message}\n`);
  process.exitCode = 2;
}
