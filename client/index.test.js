import assert from 'node:assert/strict';
import { generateKeyPairSync, verify } from 'node:crypto';
import { test } from 'node:test';
import { createRequire } from 'node:module';
import { latchFetch, signedToken } from './index.js';

const { privateKey, publicKey } = generateKeyPairSync('ec', { namedCurve: 'P-256' });
const key = `my-app.${privateKey.export({ type: 'pkcs8', format: 'der' }).toString('base64url')}`;

test('signedToken creates a token that the public key verifies', async () => {
  const token = await signedToken({ key: ` ${key}\n`, audience: 'https://llm.example.com' })();
  const [header, claims, signature] = token.split('.');
  assert.deepEqual(JSON.parse(Buffer.from(header, 'base64url')), { alg: 'ES256', typ: 'JWT' });
  const { iss, aud, iat, exp } = JSON.parse(Buffer.from(claims, 'base64url'));
  assert.equal(iss, 'llmlatch:my-app');
  assert.equal(aud, 'https://llm.example.com');
  assert.equal(exp - iat, 360);
  assert.ok(iat < Date.now() / 1000 - 50, "a fast clock must not make the token look like it is from the future");
  assert.ok(verify('sha256', Buffer.from(`${header}.${claims}`),
    { key: publicKey, dsaEncoding: 'ieee-p1363' }, Buffer.from(signature, 'base64url')));
});

test('signedToken reuses a token and replaces it before it expires', async (t) => {
  t.mock.timers.enable({ apis: ['Date'], now: 1_800_000_000_000 });
  const getToken = signedToken({ key, audience: 'a' });
  const first = await getToken();
  t.mock.timers.tick(200_000);
  assert.equal(await getToken(), first);
  t.mock.timers.tick(60_000);
  assert.notEqual(await getToken(), first);
});

test('signedToken explains a missing key', async () => {
  await assert.rejects(signedToken({ key: undefined, audience: 'a' })(), /llmlatch keygen/);
  await assert.rejects(signedToken({ key, audience: '' })(), /audience is missing/);
  await assert.rejects(signedToken({ key: `"${key}"`, audience: 'a' })(), /damaged/);
  await assert.rejects(signedToken({ key: key.slice(0, -9), audience: 'a' })(), /damaged/);
});

test('latchFetch replaces the API key and keeps everything else', async () => {
  let seen;
  const send = async (input, init) => { seen = { input, init }; return new Response('ok'); };
  let calls = 0;
  const fetch = latchFetch(async () => `token-${++calls}`, { fetch: send });
  for (const headers of [{ 'X-Api-Key': 'x', a: '1' }, new Headers({ 'x-goog-api-key': 'x', a: '1' }), [['Authorization', 'Bearer x'], ['a', '1']]]) {
    await fetch('https://llm.example.com', { method: 'POST', body: 'b', headers });
    assert.deepEqual([...seen.init.headers], [['a', '1'], ['authorization', `Bearer token-${calls}`]]);
    assert.equal(seen.init.method, 'POST');
    assert.equal(seen.init.body, 'b');
  }
  await fetch(new Request('https://llm.example.com', { headers: { a: '1', 'x-api-key': 'x' } }));
  assert.deepEqual([...seen.init.headers], [['a', '1'], ['authorization', 'Bearer token-4']]);
});

test('the CommonJS version works too', async () => {
  const commonjs = createRequire(import.meta.url)('./index.cjs');
  assert.deepEqual(Object.keys(commonjs), ['latchFetch', 'signedToken']);
  assert.match(await commonjs.signedToken({ key, audience: 'a' })(), /^eyJ/);
});
