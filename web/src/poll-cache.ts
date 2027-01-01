const caches = new Set<Map<string, unknown>>();

export function keepCache<T>(cache: Map<string, T>): Map<string, T> {
  caches.add(cache);
  return cache;
}

let emptied = 0;

export const timesEmptied = (): number => emptied;

export function clearPollCaches(): void {
  emptied++;
  for (const c of caches) {
    c.clear();
  }
}
