
function isRecord(v: unknown): v is Record<string, unknown> {
  return typeof v === "object" && v !== null && !Array.isArray(v);
}

export const record = (v: unknown): Record<string, unknown> => (isRecord(v) ? v : {});

export const records = (v: unknown): Record<string, unknown>[] =>
  Array.isArray(v) ? v.filter((x): x is Record<string, unknown> => isRecord(x)) : [];

export const text = (v: unknown): string | undefined => (typeof v === "string" ? v : undefined);

export const flag = (v: unknown): boolean | undefined => (typeof v === "boolean" ? v : undefined);

export const quantity = (v: unknown): number | undefined => (typeof v === "number" ? v : undefined);

export const texts = (v: unknown): string[] | undefined =>
  Array.isArray(v) ? v.filter((x): x is string => typeof x === "string") : undefined;

export const quantities = (v: unknown): number[] | undefined =>
  Array.isArray(v) ? v.filter((x): x is number => typeof x === "number") : undefined;

export function oneOf<T extends string>(choices: readonly T[], v: unknown): v is T {
  return choices.some((c) => c === v);
}