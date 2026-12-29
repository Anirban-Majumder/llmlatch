// Calls a real Ollama through llmlatch with each SDK from docs/clients.md.
import Anthropic from '@anthropic-ai/sdk';
import { createOpenAICompatible } from '@ai-sdk/openai-compatible';
import { generateText, streamText } from 'ai';
import { latchFetch, signedToken } from 'llmlatch';
import { Ollama } from 'ollama';
import OpenAI from 'openai';

const base = 'http://127.0.0.1:8484/ollama';
const model = 'smollm2:135m';
const messages = [{ role: 'user', content: 'Say hello' }];
const fetch = latchFetch(signedToken({ key: process.env.LLMLATCH_KEY, audience: process.env.LLMLATCH_AUDIENCE }));

const openai = new OpenAI({ baseURL: `${base}/v1`, apiKey: 'unused', fetch });
const ollama = new Ollama({ host: base, fetch });
const anthropic = new Anthropic({ baseURL: base, apiKey: 'unused', fetch });
const aiSdk = createOpenAICompatible({ name: 'ollama', baseURL: `${base}/v1`, fetch });

async function collect(stream, text) {
  const parts = [];
  for await (const part of stream) parts.push(text(part) ?? '');
  if (parts.length < 2) throw new Error('the answer was not streamed');
  return parts.join('');
}

const checks = {
  'OpenAI': async () => (await openai.chat.completions.create({ model, messages })).choices[0].message.content,
  'OpenAI, streaming': async () => collect(await openai.chat.completions.create({ model, messages, stream: true }), (p) => p.choices[0]?.delta.content),
  'Ollama': async () => (await ollama.chat({ model, messages })).message.content,
  'Ollama, streaming': async () => collect(await ollama.chat({ model, messages, stream: true }), (p) => p.message.content),
  'Anthropic': async () => (await anthropic.messages.create({ model, messages, max_tokens: 50 })).content[0].text,
  'AI SDK': async () => (await generateText({ model: aiSdk(model), prompt: 'Say hello' })).text,
  'AI SDK, streaming': async () => collect(streamText({ model: aiSdk(model), prompt: 'Say hello' }).textStream, (p) => p),
  'Ollama refuses to pull': async () => ollama.pull({ model }).then(() => { throw new Error('it was allowed'); }, (error) => error.message),
};

for (const [name, check] of Object.entries(checks)) {
  try {
    const answer = await check();
    if (!answer) throw new Error('empty answer');
    console.log(`ok   ${name}: ${answer.slice(0, 60).replace(/\s+/g, ' ')}`);
  } catch (error) {
    console.log(`FAIL ${name}: ${error.stack}`);
    process.exitCode = 1;
  }
}
