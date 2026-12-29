// No dependencies, and only Web APIs, so it runs on Node.js, Bun, Deno and edge
// runtimes.

/**
 * A fetch that proves to llmlatch which app is calling. Pass it to any LLM SDK
 * that accepts a custom fetch.
 */
export function latchFetch(getToken, { fetch: send = globalThis.fetch } = {}) {
  return async (input, init) => {
    const headers = new Headers(init?.headers ?? (input instanceof Request ? input.headers : undefined));
    // SDKs put their API key in one of these. The token replaces it.
    headers.delete('x-api-key');
    headers.delete('x-goog-api-key');
    headers.set('authorization', `Bearer ${await getToken()}`);
    return send(input, { ...init, headers });
  };
}

const LIFE = 300; // seconds; llmlatch refuses more than 600
const MARGIN = 60;

/**
 * Creates tokens from a key made with "llmlatch keygen", for apps on platforms
 * without an identity service. Reuses a token until shortly before it expires.
 */
export function signedToken({ key, audience }) {
  let signer;
  let cached;
  return async () => {
    const now = Math.floor(Date.now() / 1000);
    if (cached && cached.exp - MARGIN > now) return cached.token;

    const dot = (key ?? '').trim().indexOf('.');
    if (dot < 1 || !audience) {
      throw new Error('llmlatch: signedToken needs the key from "llmlatch keygen" and the audience from the config');
    }
    const app = key.trim().slice(0, dot);
    signer ??= crypto.subtle.importKey(
      'pkcs8', decode(key.trim().slice(dot + 1)), { name: 'ECDSA', namedCurve: 'P-256' }, false, ['sign'],
    );
    const exp = now + LIFE;
    const body = [{ alg: 'ES256', typ: 'JWT' }, { iss: `llmlatch:${app}`, aud: audience, iat: now, exp }]
      .map((part) => encode(new TextEncoder().encode(JSON.stringify(part))))
      .join('.');
    const signature = await crypto.subtle.sign(
      { name: 'ECDSA', hash: 'SHA-256' }, await signer, new TextEncoder().encode(body),
    );
    const token = `${body}.${encode(new Uint8Array(signature))}`;
    cached = { token, exp };
    return token;
  };
}

function encode(bytes) {
  return btoa(String.fromCharCode(...bytes)).replace(/\+/g, '-').replace(/\//g, '_').replace(/=+$/, '');
}

function decode(text) {
  return Uint8Array.from(atob(text.replace(/-/g, '+').replace(/_/g, '/')), (c) => c.charCodeAt(0));
}
