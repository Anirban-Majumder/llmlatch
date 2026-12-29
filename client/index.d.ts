export type GetToken = () => string | Promise<string>;

/**
 * A `fetch` that proves to llmlatch which app is calling. Pass it to any LLM SDK
 * that accepts a custom `fetch`, with any placeholder as the API key.
 *
 * @param getToken Called for every request, because tokens are short-lived.
 */
export function latchFetch(
  getToken: GetToken,
  options?: { fetch?: typeof globalThis.fetch },
): typeof globalThis.fetch;

/**
 * Creates tokens from a key made with `llmlatch keygen`, for apps on platforms
 * without an identity service.
 */
export function signedToken(options: {
  /** The secret from `llmlatch keygen`. */
  key: string | undefined;
  /** The `audience` in the llmlatch config. */
  audience: string;
}): () => Promise<string>;
