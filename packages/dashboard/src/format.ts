export const money = (usd: number): string => {
  if (usd === 0) return '$0';
  const rounded = Number(usd.toPrecision(2));
  if (rounded >= 1) return `$${usd.toFixed(2)}`;
  // Written out in full, because a number below a millionth would otherwise print as 5e-7.
  return `$${rounded.toFixed(12).replace(/0+$/, '')}`;
};
// Rounded before choosing the unit, so 999.6 reads as 1.0 s and not as 1000 ms.
export const ms = (n: number): string => (Math.round(n) < 1000 ? `${Math.round(n)} ms` : `${(n / 1000).toFixed(1)} s`);
export const count = (n: number): string => n.toLocaleString('en');
