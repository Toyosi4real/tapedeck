export { money } from '../../client/src/money.ts';
// Rounded before choosing the unit, so 999.6 reads as 1.0 s and not as 1000 ms.
export const ms = (n: number): string => (Math.round(n) < 1000 ? `${Math.round(n)} ms` : `${(n / 1000).toFixed(1)} s`);
export const count = (n: number): string => n.toLocaleString('en');

/** A moment as the clock showed it here. The day is left out today, when it would only be noise. */
export const when = (iso: string, now = new Date()): string => {
  const at = new Date(iso);
  if (Number.isNaN(at.getTime())) return 'unknown';
  const time = at.toLocaleTimeString('en-GB');
  return at.toDateString() === now.toDateString() ? time : `${at.toLocaleDateString('en-GB', { day: 'numeric', month: 'short', year: 'numeric' })}, ${time}`;
};
