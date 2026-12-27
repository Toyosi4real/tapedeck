/** A cost in dollars, kept readable from fractions of a cent upwards. */
export const money = (usd: number): string => {
  if (usd === 0) return '$0';
  const rounded = Number(usd.toPrecision(2));
  if (rounded >= 1) return `$${usd.toFixed(2)}`;
  // Written out in full, because a number below a millionth would otherwise print as 5e-7.
  return `$${rounded.toFixed(12).replace(/0+$/, '')}`;
};
