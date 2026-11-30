// Encodes test fixtures as the server's JSON wire does, with times as Unix seconds.

/** Serialize value as wire JSON, encoding every Date as seconds since the Unix epoch. */
export function wireJSON(value: unknown): string {
  return JSON.stringify(value, function (this: Record<string, unknown>, key: string, encoded: unknown): unknown {
    const raw = this[key];
    return raw instanceof Date ? raw.getTime() / 1000 : encoded;
  });
}

/** Round-trip value through wire JSON, as a fetch response body does. */
export function toWire(value: unknown): unknown {
  return value === undefined ? undefined : JSON.parse(wireJSON(value));
}

/** Build a JSON response whose body is the wire encoding of value. */
export function wireResponse(value: unknown, init?: ResponseInit): Response {
  const headers = new Headers(init?.headers);
  if (!headers.has("content-type")) headers.set("content-type", "application/json");
  return new Response(wireJSON(value), { ...init, headers });
}

/** The JSON wire shape of T, with every Date as seconds since the Unix epoch. */
export type Wire<T> = T extends Date
  ? number
  : T extends readonly (infer E)[]
    ? Wire<E>[]
    : T extends object
      ? { [K in keyof T]: Wire<T[K]> }
      : T;
