<img src="https://raw.githubusercontent.com/Anirban-Majumder/llmlatch/main/docs/assets/banner.svg" width="100%" alt="llmlatch">

Call your own LLM server (Ollama, LM Studio, vLLM, a gateway...) from a deployed app, through [llmlatch](https://github.com/Anirban-Majumder/llmlatch) on your machine. No dependencies; runs on Node.js, Bun, Deno and edge runtimes.

```ts
import OpenAI from 'openai';
import { getVercelOidcToken } from '@vercel/oidc';
import { latchFetch } from 'llmlatch';

const llm = new OpenAI({
  baseURL: 'https://llm.example.com/ollama/v1',
  apiKey: 'unused',
  fetch: latchFetch(() => getVercelOidcToken({ audience: 'https://llm.example.com' })),
});
```

On a platform without an identity service, sign tokens with a key from `llmlatch keygen`:

```ts
import { latchFetch, signedToken } from 'llmlatch';

const llmFetch = latchFetch(signedToken({ key: process.env.LLMLATCH_KEY, audience: 'https://llm.example.com' }));
```

[Other SDKs and platforms](https://github.com/Anirban-Majumder/llmlatch/blob/main/docs/clients.md)
