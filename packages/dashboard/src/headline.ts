import { money } from './format.ts';

/** What is true of the calls so far, in one line. `mode` is how the proxy treats apps without a session. */
export function headline({ mode, live, replays, saved }: { mode: string; live: number; replays: number; saved: number }): string {
  if (saved > 0) return `Replays have saved you ${money(saved)}`;
  if (replays > 0) return 'Played from tape, free of charge'; // the price of the model is not known
  if (live > 0) return mode === 'pass' ? 'Passing calls through. Nothing is recorded.' : 'Recording. The next run is free.';
  return 'No call has been answered yet';
}

/** What the first page says before any call, which depends on what a call would do. */
export const WELCOME: Record<string, { title: string; text: string }> = {
  auto: { title: 'Ready to record', text: 'Point your app at Tapedeck, then use it as normal. New calls are recorded, and repeated ones are played from tape.' },
  record: { title: 'Ready to record', text: 'Point your app at Tapedeck, then use it as normal. Every call goes to the provider, and the tape is replaced when Tapedeck stops.' },
  replay: { title: 'Ready to replay', text: 'Point your app at Tapedeck, then use it as normal. Calls are only played from tape, and nothing reaches a provider.' },
  pass: { title: 'Ready to pass calls on', text: 'Point your app at Tapedeck, then use it as normal. Calls go to the provider, and no tape is read or written.' },
};
