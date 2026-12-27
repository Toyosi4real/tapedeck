export { money } from '../../client/src/money.ts';
// Rounded before choosing the unit, so 999.6 reads as 1.0 s and not as 1000 ms.
export const ms = (n: number): string => (Math.round(n) < 1000 ? `${Math.round(n)} ms` : `${(n / 1000).toFixed(1)} s`);
export const count = (n: number): string => n.toLocaleString('en');
