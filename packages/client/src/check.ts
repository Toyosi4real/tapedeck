import { bodyText, type Tape } from './tape.ts';
import { answerText } from './transcript.ts';

export interface Problem { call: number; text: string }

// Keep in step with the list in proxy/internal/tape/match.go.
const SECRET = /\bsk-[A-Za-z0-9_-]{16,}|gh[pousr]_[A-Za-z0-9]{30,}|github_pat_[A-Za-z0-9_]{30,}|AKIA[0-9A-Z]{16}|AIza[A-Za-z0-9_-]{30,}|hf_[A-Za-z0-9]{30,}|gsk_[A-Za-z0-9]{40,}|xai-[A-Za-z0-9]{40,}|glpat-[A-Za-z0-9_-]{20,}|xox[abprs]-[A-Za-z0-9-]{10,}|Bearer [A-Za-z0-9._~+/-]{20,}=*|-----BEGIN [A-Z ]*PRIVATE KEY-----/;
// Not an address: the remote of a git repository (git@host:path), or an image for sharp screens (logo@2x.png).
// Nor is one that can belong to nobody, because its domain is set aside for examples and tests.
// It starts where such a run of characters does: tried from each letter of a silent sound, which is
// thousands of A in a row, it would take hours.
const EMAIL = /(?<![A-Za-z0-9._%+-])[A-Za-z0-9._%+-]+@(?!example\.|test\.|\dx\.)(?![A-Za-z0-9.-]*(?:\.(?:test|example|invalid|localhost)|\.example\.(?:com|net|org))(?![A-Za-z0-9-]|\.[A-Za-z0-9]))[A-Za-z0-9-]+\.[A-Za-z]{2,}(?![A-Za-z0-9.-]*:[\w~/])/;

/** Turns JSON escapes back into characters. The n of a line break would otherwise hide a key after it, and be taken for the start of an address. */
const unescaped = (json: string): string => json.replace(/\\(?:u([0-9a-fA-F]{4})|[bfnrt])/g, (_, code?: string) => (code ? String.fromCharCode(parseInt(code, 16)) : '\n'));

const SHOWN = 4;

/** Looks for things that should not be committed. */
export function checkTape(tape: Tape): Problem[] {
  return tape.calls.flatMap((call, i) => {
    const problems: Problem[] = [];
    const say = (text: string): void => { problems.push({ call: i + 1, text }); };
    // Joining the answer finds a secret that was streamed in pieces, which the proxy cannot see.
    const text = [unescaped(JSON.stringify(call.request)), unescaped(bodyText(call.response)), unescaped(answerText(call.response))].join('\n');
    // All of them, so that one pass is enough to clean a tape. Each is named once however often it comes up.
    const all = (rule: RegExp): string[] => [...new Set(Array.from(text.matchAll(new RegExp(rule, 'g')), (m) => m[0]))];
    const some = (found: string[]): string => found.slice(0, SHOWN).join(', ') + (found.length > SHOWN ? ` and ${found.length - SHOWN} more` : '');
    const secrets = all(SECRET).map((s) => `${s.slice(0, 7)}...`);
    const emails = all(EMAIL);
    if (secrets.length) say(`looks like it contains ${secrets.length === 1 ? 'a secret' : `${secrets.length} secrets`}: ${some(secrets)}`);
    if (emails.length) say(`contains ${emails.length === 1 ? 'an email address' : `${emails.length} email addresses`}: ${some(emails)}`);
    if (call.response.status >= 400) say(`recorded an error (HTTP ${call.response.status})`);
    return problems;
  });
}
