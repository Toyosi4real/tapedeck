import { useEffect, useMemo, useRef, useState } from 'react';
import type { TapeResponse } from '../../client/src/tape.ts';

const FULL = 58;
const EMPTY = 27;

/** One reel. Its tape and its angle follow the position, so scrubbing turns it by hand. */
function Reel({ x, fill, at }: { x: number; fill: number; at: number }) {
  // The same area of tape is always shared between the two reels.
  const radius = Math.sqrt(EMPTY ** 2 + (FULL ** 2 - EMPTY ** 2) * fill);
  return (
    <g transform={`translate(${x} 70)`}>
      <circle r="66" className="flange" />
      <circle r={radius} className="tape" />
      {[0.3, 0.6, 0.85].map((k) => <circle key={k} r={EMPTY + (radius - EMPTY) * k} className="groove" />)}
      <g transform={`rotate(${-(at / 1000) * 150})`}>
        {[0, 120, 240].map((a) => <path key={a} transform={`rotate(${a})`} d="M-7 -26L-13 -62A64 64 0 0 1 13 -62L7 -26Z" className="spoke" />)}
        <circle r="25" className="hub" />
        {[0, 120, 240].map((a) => <rect key={a} transform={`rotate(${a})`} x="-2.5" y="-20" width="5" height="9" rx="1.5" className="tooth" />)}
        <circle r="6" className="spindle" />
      </g>
    </g>
  );
}

export function Reels({ progress, at }: { progress: number; at: number }) {
  return (
    <svg className="reels" viewBox="0 0 320 152" aria-hidden="true">
      <path className="path" d="M14 82C20 150 60 146 128 146H192C260 146 300 150 306 82" />
      <Reel x={76} fill={1 - progress} at={at} />
      <Reel x={244} fill={progress} at={at} />
      <rect x="138" y="132" width="44" height="18" rx="3" className="head" />
    </svg>
  );
}

const pad = (n: number, size: number): string => String(Math.floor(n)).padStart(size, '0');

/** Plays a recorded stream back with its original timing. `at` is null at the end of the tape. */
export function Deck({ response, at, onSeek }: { response: TapeResponse; at: number | null; onSeek(ms: number | null): void }) {
  const [playing, setPlaying] = useState(false);
  const end = Math.max(1, response.chunks.at(-1)?.atMs ?? 0);
  const now = at ?? end;
  const from = useRef(now);
  from.current = now;

  useEffect(() => {
    if (!playing) return;
    const started = performance.now() - from.current;
    let frame = requestAnimationFrame(function step(t) {
      const position = Math.max(0, t - started);
      if (position >= end) { onSeek(null); setPlaying(false); return; }
      onSeek(position);
      frame = requestAnimationFrame(step);
    });
    return () => cancelAnimationFrame(frame);
  }, [playing, end]);

  const play = (): void => {
    if (!playing && at === null) { from.current = 0; onSeek(0); }
    setPlaying(!playing);
  };
  return (
    <section className="deck" aria-label="Stream playback">
      <Reels progress={now / end} at={now} />
      <div className="panel">
        <div className="counter">
          <output aria-label="Position">{pad(now / 1000, 2)}<i>.</i>{pad(now % 1000, 3)}</output>
          <p>of {(end / 1000).toFixed(2)} s<br />{response.chunks.filter((c) => c.atMs <= now).length} of {response.chunks.length} pieces</p>
          <button className="play" onClick={play} aria-label={playing ? 'Pause' : 'Play'}><svg viewBox="0 0 24 24" aria-hidden="true" fill="currentColor">{playing ? <path d="M7 5h3.500v14H7zM13.500 5H17v14h-3.500z" /> : <path d="M8 4.800v14.400L19.500 12z" />}</svg></button>
        </div>
        <Wave chunks={response.chunks} end={end} now={now} onSeek={(t) => { setPlaying(false); onSeek(t); }} />
      </div>
    </section>
  );
}

/** Each bar is one piece of the stream: where it stands is when it arrived, its height is how much came. */
function Wave({ chunks, end, now, onSeek }: { chunks: TapeResponse['chunks']; end: number; now: number; onSeek(ms: number): void }) {
  const bars = useMemo(() => {
    const sizes = chunks.map((c) => Math.sqrt((c.text ?? c.base64 ?? '').length));
    const most = Math.max(...sizes, 1);
    return chunks.map((c, i) => ({ t: c.atMs, x: 3 + (c.atMs / end) * 994, h: 8 + (sizes[i]! / most) * 60 }));
  }, [chunks, end]);
  return (
    <div className="wave">
      <svg viewBox="0 0 1000 80" preserveAspectRatio="none" aria-hidden="true">
        <line x1="0" x2="1000" y1="40" y2="40" className="axis" />
        {bars.map((b, i) => <line key={i} x1={b.x} x2={b.x} y1={40 - b.h / 2} y2={40 + b.h / 2} className={b.t <= now ? 'past' : ''} />)}
      </svg>
      <input type="range" aria-label="Position in the stream" min={0} max={end} step={1} value={Math.round(now)} aria-valuetext={`${(now / 1000).toFixed(2)} seconds`} onChange={(e) => onSeek(Number(e.target.value))} />
    </div>
  );
}
