const caches = new Set<Map<string, unknown>>();

export function keepCache<T>(cache: Map<string, T>): Map<string, T> {
  caches.add(cache);
  return cache;
}

export function clearPollCaches(): void {
  for (const c of caches) {
    c.clear();
  }
}
