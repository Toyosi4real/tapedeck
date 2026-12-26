export const money = (usd: number): string => (usd === 0 ? '$0' : usd < 1 ? `$${Number(usd.toPrecision(2))}` : `$${usd.toFixed(2)}`);
export const ms = (n: number): string => (n < 1000 ? `${Math.round(n)} ms` : `${(n / 1000).toFixed(1)} s`);
export const count = (n: number): string => n.toLocaleString('en');
