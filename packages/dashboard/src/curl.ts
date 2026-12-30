import type { TapeRequest } from '../../client/src/tape.ts';

const quote = (s: string): string => `'${s.replaceAll("'", `'\\''`)}'`;

// Keys are never on a tape, so the command names the variable that each provider's library reads.
const HEADERS: Record<string, string[]> = {
  anthropic: ['-H "x-api-key: $ANTHROPIC_API_KEY"', "-H 'anthropic-version: 2023-06-01'"],
  openai: ['-H "authorization: Bearer $OPENAI_API_KEY"'],
};

/**
 * A command that makes the same call again through Tapedeck, or null for an upload, whose files
 * are not whole on a tape. It holds no key: the shell fills that in when the command runs.
 */
export function curlFor(request: TapeRequest, provider: string, origin: string): string | null {
  if (typeof request.body === 'string') return null;
  const [, path, query] = /^([^?]*)(.*)$/s.exec(request.path)!;
  // A tape has the path decoded, apart from slashes inside a name.
  const url = `${origin}/${provider}${encodeURI(path!).replaceAll('%252F', '%2F')}${query}`;
  const stream = typeof request.body === 'object' && request.body !== null && 'stream' in request.body && request.body.stream === true;
  return [
    `curl${stream ? ' -N' : ''}${request.method === (request.body === undefined ? 'GET' : 'POST') ? '' : ` -X ${request.method}`} ${quote(url)}`,
    ...(HEADERS[provider] ?? []),
    ...(request.body === undefined ? [] : ["-H 'content-type: application/json'", `--data-raw ${quote(JSON.stringify(request.body))}`]),
  ].join(' \\\n  ');
}
