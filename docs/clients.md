# Clients

Any SDK that accepts a custom `fetch` works. `latchFetch` adds a fresh token to every request, and the SDK's API key can be any placeholder.

```sh
npm install llmlatch
```

## 1. Choose where the token comes from

**Vercel** (`npm install @vercel/oidc`)

```ts
import { getVercelOidcToken } from '@vercel/oidc';
import { latchFetch } from 'llmlatch';

const fetch = latchFetch(() => getVercelOidcToken({ audience: 'https://llm.example.com' }));
```

The project must have "Secure backend access with OIDC federation" turned on under Settings, Security. Older projects may have it off. Redeploy after turning it on.

**A key from `llmlatch keygen`**

```ts
import { latchFetch, signedToken } from 'llmlatch';

const fetch = latchFetch(signedToken({ key: process.env.LLMLATCH_KEY, audience: 'https://llm.example.com' }));
```

**Another platform:** pass a function that returns its token. [Examples](platforms.md)

`audience` is the value in your llmlatch config.

## 2. Pass it to your SDK

The URL is `https://<your URL>/<service name>`, followed by what the SDK expects.

**OpenAI**, for Ollama, LM Studio, vLLM and most others

```ts
import OpenAI from 'openai';

const llm = new OpenAI({ baseURL: 'https://llm.example.com/ollama/v1', apiKey: 'unused', fetch });
```

**AI SDK**

```ts
import { createOpenAICompatible } from '@ai-sdk/openai-compatible';

const ollama = createOpenAICompatible({ name: 'ollama', baseURL: 'https://llm.example.com/ollama/v1', fetch });
// generateText({ model: ollama('llama3.2'), prompt: 'Hello' })
```

**AI SDK with Gemini**, through a gateway

```ts
import { createGoogleGenerativeAI } from '@ai-sdk/google';

const google = createGoogleGenerativeAI({ baseURL: 'https://llm.example.com/gemini/v1beta', apiKey: 'unused', fetch });
```

**Ollama**

```ts
import { Ollama } from 'ollama';

const ollama = new Ollama({ host: 'https://llm.example.com/ollama', fetch });
```

**Anthropic**

```ts
import Anthropic from '@anthropic-ai/sdk';

const claude = new Anthropic({ baseURL: 'https://llm.example.com/ollama', apiKey: 'unused', fetch });
```

## Python

Needs `pip install openai "pyjwt[crypto]"` and a key from `llmlatch keygen`.

```python
import base64, os, time

import jwt
import httpx
from cryptography.hazmat.primitives.serialization import load_der_private_key
from openai import DefaultHttpxClient, OpenAI


class LatchAuth(httpx.Auth):
    def __init__(self, key, audience):
        self.app, encoded = key.split(".", 1)
        self.key = load_der_private_key(base64.urlsafe_b64decode(encoded + "=" * (-len(encoded) % 4)), None)
        self.audience = audience

    def auth_flow(self, request):
        now = int(time.time())
        claims = {"iss": f"llmlatch:{self.app}", "aud": self.audience, "iat": now, "exp": now + 300}
        request.headers["Authorization"] = "Bearer " + jwt.encode(claims, self.key, algorithm="ES256")
        yield request


llm = OpenAI(
    base_url="https://llm.example.com/ollama/v1",
    api_key="unused",
    http_client=DefaultHttpxClient(auth=LatchAuth(os.environ["LLMLATCH_KEY"], "https://llm.example.com")),
)
```

## curl

```sh
export LLMLATCH_KEY=...
curl https://llm.example.com/ollama/v1/models \
  -H "Authorization: Bearer $(llmlatch token --audience https://llm.example.com)"
```

## Any other language

Send a JWT as `Authorization: Bearer`, `x-api-key` or `x-goog-api-key`. For a key from `llmlatch keygen`, which looks like `name.data`:

- `data` is a P-256 private key: PKCS #8, encoded as base64url
- the algorithm is `ES256`
- the claims are `iss` (`llmlatch:<name>`), `aud` (your audience), `iat` and `exp`, at most 10 minutes later
