import { keepCache } from "./poll-cache";

export const keptFor = 300_000;

const prefix = "kubehenge-kept-";

interface Stored<T> {
  user: string;
  at: number;
  entries: [string, T][];
}

const isStored = <T>(s: unknown): s is Stored<T> =>
  typeof s === "object" &&
  s !== null &&
  "at" in s &&
  typeof s.at === "number" &&
  "user" in s &&
  typeof s.user === "string" &&
  "entries" in s &&
  Array.isArray(s.entries);

let user = "";

function load<T>(name: string): Stored<T> | undefined {
  try {
    const text = sessionStorage.getItem(prefix + name);
    const s: unknown = text === null ? undefined : JSON.parse(text);
    return isStored<T>(s) && Date.now() - s.at < keptFor ? s : undefined;
  } catch {
    return undefined;
  }
}

class StoredCache<T> extends Map<string, T> {
  readonly name: string;
  owner = "";

  constructor(name: string) {
    super();
    this.name = name;
    this.restore();
  }

  restore(): void {
    const s = load<T>(this.name);
    super.clear();
    this.owner = s?.user ?? "";
    for (const [k, v] of s?.entries ?? []) {
      super.set(k, v);
    }
  }

  override set(key: string, value: T): this {
    super.set(key, value);
    this.owner = user;
    const s: Stored<T> = { user, at: Date.now(), entries: [...this.entries()] };
    try {
      sessionStorage.setItem(prefix + this.name, JSON.stringify(s));
    } catch {
    }
    return this;
  }

  override clear(): void {
    super.clear();
    this.owner = "";
    try {
      sessionStorage.removeItem(prefix + this.name);
    } catch {
    }
  }
}

const stored = new Set<StoredCache<unknown>>();

export function keptCache<T>(name: string): Map<string, T> {
  const c = new StoredCache<T>(name);
  stored.add(c);
  return keepCache(c);
}

export function keptUser(name: string): void {
  user = name;
  for (const c of stored) {
    if (c.owner !== "" && c.owner !== name) {
      c.clear();
    }
  }
}

export function restoreKept(): void {
  for (const c of stored) {
    c.restore();
  }
}
