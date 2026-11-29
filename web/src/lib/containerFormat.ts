/** MB 人性化：1024 及以上转 GB。 */
export function formatMb(value: number): string {
  return value >= 1024 ? `${(value / 1024).toFixed(1)} GB` : `${value} MB`;
}
