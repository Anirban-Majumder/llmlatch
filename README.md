<p align="center"><img src="docs/logo.svg" alt="llmlatch"></p>

<p align="center"><b>Use the LLM on your own machine from your deployed apps. Nobody else gets in.</b></p>

<p align="center">
  <a href="https://github.com/Anirban-Majumder/llmlatch/actions/workflows/ci.yml"><img src="https://github.com/Anirban-Majumder/llmlatch/actions/workflows/ci.yml/badge.svg" alt="CI"></a>
  <a href="https://github.com/Anirban-Majumder/llmlatch/releases/latest"><img src="https://img.shields.io/github/v/release/Anirban-Majumder/llmlatch" alt="Latest release"></a>
  <a href="LICENSE"><img src="https://img.shields.io/badge/license-MIT-blue" alt="MIT license"></a>
</p>

You have Ollama, LM Studio, vLLM or an LLM gateway at home or on a server. You want your app on Vercel, or anywhere else, to use it. Ollama has no login, so putting it on the internet gives your GPU to everyone.

llmlatch sits in front of it and checks who is calling. Your app proves itself with a short-lived signed token from the platform it runs on, so **there is no API key to store or leak**. Anyone without a valid token has their connection closed without a response.

```mermaid
flowchart LR
    app["Your app<br>(Vercel, Fly.io, a VPS...)"] -- "HTTPS + signed token" --> latch
    other["Everyone else"] -- "connection closed" --x latch
    subgraph machine["Your machine"]
        latch["llmlatch"] --> llm["Ollama, LM Studio,<br>vLLM, LiteLLM, Bifrost..."]
    end
```

## Quick start

**1. On the machine with the LLM** (Linux or macOS):

```sh
curl -fsSL https://raw.githubusercontent.com/Anirban-Majumder/llmlatch/main/install.sh | sh
```

It finds your LLM server, asks where your app runs and how to reach this machine, and prints the exact commands and code for your setup. No public IP or domain is needed: [Tailscale Funnel](docs/expose.md#tailscale-funnel) works from home, for free.

**2. In your app**, for example on Vercel:

```sh
npm install llmlatch openai @vercel/oidc
```

```ts
import OpenAI from 'openai';
import { getVercelOidcToken } from '@vercel/oidc';
import { latchFetch } from 'llmlatch';

const llm = new OpenAI({
  baseURL: 'https://my-machine.my-tailnet.ts.net/ollama/v1',
  apiKey: 'unused',
  fetch: latchFetch(() => getVercelOidcToken({ audience: 'https://my-machine.my-tailnet.ts.net' })),
});
```

That's it. The AI SDK, Anthropic, Gemini and Ollama SDKs and Python work the same way: see [clients](docs/clients.md).

> [!IMPORTANT]
> llmlatch proves that a request came from *your app*. It cannot know whether the visitor using your app should be allowed to. Put a login or a rate limit on any route that calls a model.

## What works with it

| | |
| --- | --- |
| **LLM servers** | Anything with an OpenAI, Ollama, Anthropic or Gemini API: Ollama, LM Studio, vLLM, llama.cpp, LocalAI, Jan, LiteLLM, Bifrost... |
| **Platforms with built-in identity** | Vercel, and any platform that issues OpenID Connect tokens, such as Fly.io, Google Cloud, AWS and GitHub Actions. [Setup for each](docs/platforms.md) |
| **Everywhere else** | Railway, a VPS, your laptop: `llmlatch keygen` makes a key pair. Your app signs its own tokens, and llmlatch only knows the public key |
| **Ways to reach your machine** | Tailscale Funnel, Cloudflare Tunnel, or your own Nginx or Caddy. [How to](docs/expose.md) |

## Configuration

The wizard writes this file for you. It can hold any number of apps and LLM servers.

```yaml
audience: https://my-machine.my-tailnet.ts.net

apps:                       # who may connect
  - name: my-sites
    vercel:
      team: acme
      team_id: team_xxxxxxxxxxxxxxxxxxxxxxxx
      projects: ["*"]
      environments: [production, preview]
  - name: my-vps
    public_key: MFkwEwYHKoZIzj0CAQYIKoZIzj0DAQcDQgAE...

services:                   # what they may use
  - name: ollama
    type: ollama
    upstream: http://127.0.0.1:11434
    models: ["llama3*", "qwen3*"]
```

Run `llmlatch check` after a change: it tests the file, the login providers and your LLM servers. [All settings](docs/configuration.md)

## How it stays safe

- **Strangers learn nothing.** A missing, forged or expired token closes the connection. The reason is only in your log.
- **Only models are shared.** Endpoints that pull or delete models, upload files or change settings are blocked, even for your own apps.
- **Your secrets stay home.** The caller's token is removed before the request reaches your LLM server, and the server's own key, if it has one, is added on your machine.
- **Mistakes fail closed.** A misspelt setting stops llmlatch from starting instead of being ignored.

Details, limits and what it does *not* protect against: [security](docs/security.md).

## Other ways to install

- **Docker:** `ghcr.io/anirban-majumder/llmlatch`. [Example](docs/configuration.md#docker)
- **Go:** `go install github.com/Anirban-Majumder/llmlatch@latest`
- **Windows, or by hand:** [download a release](https://github.com/Anirban-Majumder/llmlatch/releases)
- **Servers:** a [locked-down systemd service](packaging/llmlatch.service)

To update, run the install command again. To remove it: `llmlatch service uninstall`, then delete the binary and the folder that `llmlatch where` prints.

## Questions

**How is this different from an API key?** A key is one secret that works for anyone who has it, until you notice and change it. These tokens expire within hours, are created by the platform for one app, and only work on your machine.

**Why not a VPN such as WireGuard or Tailscale?** If your app can join one, use it. Serverless functions generally can't: many short-lived copies run at once, and each would need its own device identity.

**Can a website or mobile app call it directly?** No. Anything inside them can be copied by their users. Call it from your backend.

**What does a refused app see?** A connection error, not a 401. If your own app can't connect, look for `dropped` in the llmlatch log: it says exactly which check failed.

## Contributing

Issues and pull requests are welcome. [CONTRIBUTING.md](CONTRIBUTING.md) has the setup, and [SECURITY.md](SECURITY.md) explains how to report a vulnerability.

[MIT](LICENSE)
