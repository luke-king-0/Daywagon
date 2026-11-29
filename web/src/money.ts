// Formats integer cents as dollars, e.g. 13900 -> "$139.00" and -2000 -> "−$20.00".
export function formatMoney(cents: number): string {
  const abs = Math.abs(cents);
  const dollars = Math.floor(abs / 100).toLocaleString('en-US');
  const rem = String(abs % 100).padStart(2, '0');
  return `${cents < 0 ? '−' : ''}$${dollars}.${rem}`;
}
