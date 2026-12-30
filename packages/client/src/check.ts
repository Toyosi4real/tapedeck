import { bodyText, type Tape } from './tape.ts';
import { answerText } from './transcript.ts';

export interface Problem { call: number; text: string }

// Keep in step with the list in proxy/internal/tape/match.go.
const SECRET = /\bsk-[A-Za-z0-9_-]{16,}|gh[pousr]_[A-Za-z0-9]{30,}|github_pat_[A-Za-z0-9_]{30,}|AKIA[0-9A-Z]{16}|AIza[A-Za-z0-9_-]{30,}|xox[abprs]-[A-Za-z0-9-]{10,}|Bearer [A-Za-z0-9._~+/-]{20,}=*|-----BEGIN [A-Z ]*PRIVATE KEY-----/;
// Not an address: the remote of a git repository (git@host:path), or an image for sharp screens (logo@2x.png).
const EMAIL = /[A-Za-z0-9._%+-]+@(?!example\.|test\.|\dx\.)[A-Za-z0-9-]+\.[A-Za-z]{2,}(?![A-Za-z0-9.-]*:[\w~/])/;

/** Looks for things that should not be committed. */
export function checkTape(tape: Tape): Problem[] {
  return tape.calls.flatMap((call, i) => {
    const problems: Problem[] = [];
    const say = (text: string): void => { problems.push({ call: i + 1, text }); };
    // Joining the answer finds a secret that was streamed in pieces, which the proxy cannot see.
    const text = [JSON.stringify(call.request), bodyText(call.response), answerText(call.response)].join('\n');
    const secret = SECRET.exec(text);
    const email = EMAIL.exec(text);
    if (secret) say(`looks like it contains a secret: ${secret[0].slice(0, 7)}...`);
    if (email) say(`contains an email address: ${email[0]}`);
    if (call.response.status >= 400) say(`recorded an error (HTTP ${call.response.status})`);
    return problems;
  });
}
