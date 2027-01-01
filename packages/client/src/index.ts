import { spawn, type ChildProcess } from 'node:child_process';
import { createInterface } from 'node:readline';
import { faultPlan, repeatHint, type Faults, type Resilience } from './faults.ts';

export * from './tape.ts';
export * from './transcript.ts';
export * from './diff.ts';
export { alignCalls, type Pair } from './align.ts';
export * from './faults.ts';
export { checkTape, type Problem } from './check.ts';

/** auto: replay what is on the tape, record the rest. replay: never call out. record: replace the tape. pass: no tapes. */
export type Mode = 'auto' | 'replay' | 'record' | 'pass';

export interface Options {
  /** Folder that holds the tapes. Default: `tapes`. */
  tapes?: string;
  /** Most to spend, in dollars, before calls are refused. */
  budgetUsd?: number;
  /** Body fields that change on every run, such as `metadata.user_id`. */
  ignore?: string[];
  /** Extra providers, or other addresses for `anthropic` and `openai`. */
  upstreams?: Record<string, string>;
  /** Replay speed. 1 is as recorded, 0 (the default) is without waiting. */
  speed?: number;
  /** JSON file with more model prices. */
  prices?: string;
  /** Path of the proxy. Default: `$TAPEDECK_BIN`, then `tapedeck` on the PATH. */
  binary?: string;
}

export interface Session {
  /** Address to give the provider's library, for example `new Anthropic({ baseURL: session.url('anthropic') })`. */
  url(provider: string): string;
  /** Ends the session. In record mode the new tape is only saved when `ok` is true. `faults` is there when the session had faults. */
  finish(ok: boolean): Promise<{ calls: number; unused: number; faults?: Resilience }>;
  /** How the app has coped with the faults so far: what was injected, and whether it retried, waited or gave up. */
  resilience(): Promise<Resilience>;
  /** The faults of this session and the seed that decides them, if it has any. */
  readonly faults?: { scenario?: string; seed: number };
}

export interface TapeOptions {
  mode?: Mode;
  /** Fail if a recording on the tape was never asked for. */
  allRecordingsUsed?: boolean;
  /**
   * Make replayed calls fail the way providers do, to test how the app copes. Only calls that are
   * answered from tape get a fault, so this never reaches a provider and costs nothing.
   */
  faults?: Faults;
}

export const defaultMode = (env: NodeJS.ProcessEnv = process.env): Mode => {
  const wanted = env.TAPEDECK_MODE;
  // Some tools set CI=false or CI=0 on a developer's machine, and that is not a CI run.
  if (!wanted) return env.CI && !['0', 'false'].includes(env.CI.toLowerCase()) ? 'replay' : 'auto';
  if (!['auto', 'replay', 'record', 'pass'].includes(wanted)) throw new Error(`TAPEDECK_MODE is "${wanted}". Use auto, replay, record or pass.`);
  return wanted as Mode;
};

export class Tapedeck {
  readonly url: string;
  readonly #child: ChildProcess;
  private constructor(url: string, child: ChildProcess) { this.url = url; this.#child = child; }

  /** Starts a proxy on a free port. It stops by itself when this program ends, even after a crash. */
  static async start(o: Options = {}): Promise<Tapedeck> {
    const binary = o.binary || process.env.TAPEDECK_BIN || 'tapedeck'; // a variable that is set to nothing counts as not set
    const args = ['--child', '--port', '0', '--tapes', o.tapes ?? 'tapes'];
    if (o.budgetUsd !== undefined) args.push('--budget', String(o.budgetUsd));
    if (o.speed !== undefined) args.push('--speed', String(o.speed));
    if (o.prices) args.push('--prices', o.prices);
    for (const field of o.ignore ?? []) args.push('--ignore', field);
    for (const [name, url] of Object.entries(o.upstreams ?? {})) args.push('--upstream', `${name}=${url}`);

    const child = spawn(binary, args, { stdio: ['pipe', 'pipe', 'pipe'] });
    let stderr = '';
    child.stderr.on('data', (d: Buffer) => { stderr += d.toString(); });
    const lines = createInterface({ input: child.stdout });
    const url = await new Promise<string>((resolve, reject) => {
      lines.once('line', (line) => {
        try { resolve((JSON.parse(line) as { url: string }).url); } catch { reject(new Error(`"${binary}" is not the Tapedeck proxy. It printed "${line}"`)); }
      });
      child.once('error', (e: NodeJS.ErrnoException) => reject(e.code === 'ENOENT' ? new Error(`Could not find the Tapedeck proxy at "${binary}". Build it, then set TAPEDECK_BIN to its path.`) : new Error(`Could not start the Tapedeck proxy at "${binary}" (${e.code}). TAPEDECK_BIN needs the path of the program itself.`, { cause: e })));
      child.once('close', (code) => reject(new Error(stderr.trim() || `The Tapedeck proxy stopped with code ${code}`)));
    });
    // The proxy must not keep this program running once its own work is done.
    child.unref();
    for (const pipe of [child.stdin, child.stdout, child.stderr]) (pipe as unknown as { unref(): void }).unref();
    return new Tapedeck(url, child);
  }

  async #post<T>(path: string, body: unknown): Promise<T> {
    // On its own, fetch only says "fetch failed".
    const response = await fetch(`${this.url}/_tapedeck/${path}`, { method: 'POST', headers: { 'content-type': 'application/json' }, body: JSON.stringify(body) })
      .catch((cause: unknown) => { throw new Error(`The Tapedeck proxy at ${this.url} is not answering. It may have stopped.`, { cause }); });
    const data = await response.json().catch(() => ({})) as T & { error?: { message: string } };
    if (!response.ok) throw new Error(data.error?.message ?? `Tapedeck answered with HTTP ${response.status}`);
    return data;
  }

  async #get<T>(path: string): Promise<T> {
    const response = await fetch(`${this.url}/_tapedeck/${path}`)
      .catch((cause: unknown) => { throw new Error(`The Tapedeck proxy at ${this.url} is not answering. It may have stopped.`, { cause }); });
    const data = await response.json().catch(() => ({})) as T & { error?: { message: string } };
    if (!response.ok) throw new Error(data.error?.message ?? `Tapedeck answered with HTTP ${response.status}`);
    return data;
  }

  async session(tape: string, mode: Mode = defaultMode(), faults?: Faults): Promise<Session> {
    const { id, urls, faults: plan } = await this.#post<{ id: string; urls: Record<string, string>; faults?: { scenario?: string; seed: number } }>('sessions', { tape, mode, ...(faults ? { faults: faultPlan(faults) } : {}) });
    return {
      faults: plan,
      resilience: () => this.#get(`sessions/${id}/faults`),
      url: (provider) => {
        const url = urls[provider];
        if (!url) throw new Error(`Tapedeck has no provider called "${provider}". It knows ${Object.keys(urls).join(', ')}.`);
        // The two libraries expect different things from a base address.
        return provider === 'openai' ? `${url}/v1` : url;
      },
      finish: (ok) => this.#post(`sessions/${id}/finish`, { ok }),
    };
  }

  /**
   * Runs a function against a tape, usually one test. If it throws, a new recording is thrown
   * away and the old tape stays.
   */
  async withTape<T>(tape: string, run: (session: Session) => Promise<T>, options: TapeOptions = {}): Promise<T> {
    const session = await this.session(tape, options.mode, options.faults);
    let result: T;
    try { result = await run(session); } catch (error) {
      await session.finish(false).catch(() => { /* the first error matters more */ });
      // Without the seed, a test that only fails on some days could not be run again as it was.
      if (session.faults && error instanceof Error && !error.message.includes('TAPEDECK_SEED=')) {
        try { error.message += `\n${repeatHint(session.faults)}`; } catch { /* some errors cannot be changed */ }
      }
      throw error;
    }
    const { unused } = await session.finish(true);
    if (options.allRecordingsUsed && unused > 0) throw new Error(`${unused} recorded call${unused > 1 ? 's were' : ' was'} never made. Record tape "${tape}" again if that is intended.`);
    return result;
  }

  async close(): Promise<void> {
    if (this.#child.exitCode !== null || this.#child.signalCode !== null) return;
    const closed = new Promise((resolve) => this.#child.once('exit', resolve));
    this.#child.ref();
    this.#child.stdin?.end();
    await closed;
  }
}
