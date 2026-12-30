<img src="docs/assets/banner.svg" width="100%" alt="llmlatch: use your local LLM from your deployed apps. Nobody else gets in.">

<p align="center">
  <a href="https://www.npmjs.com/package/llmlatch"><img src="https://img.shields.io/npm/v/llmlatch?style=flat-square&label=npm&labelColor=12297F&color=1F45D8" alt="npm version"></a>
  <a href="https://github.com/Anirban-Majumder/llmlatch/releases/latest"><img src="https://img.shields.io/github/v/release/Anirban-Majumder/llmlatch?style=flat-square&label=release&labelColor=12297F&color=1F45D8" alt="Latest release"></a>
  <a href="https://github.com/Anirban-Majumder/llmlatch/actions/workflows/ci.yml"><img src="https://img.shields.io/github/actions/workflow/status/Anirban-Majumder/llmlatch/ci.yml?branch=main&style=flat-square&label=tests&labelColor=12297F" alt="Tests"></a>
  <a href="LICENSE"><img src="https://img.shields.io/badge/license-MIT-1F45D8?style=flat-square&labelColor=12297F" alt="MIT license"></a>
</p>

<p align="center">
  <a href="#quick-start"><b>Quick start</b></a> &nbsp;&nbsp;
  <a href="docs/clients.md"><b>SDKs</b></a> &nbsp;&nbsp;
  <a href="docs/platforms.md"><b>Platforms</b></a> &nbsp;&nbsp;
  <a href="docs/configuration.md"><b>Configuration</b></a> &nbsp;&nbsp;
  <a href="docs/security.md"><b>Security</b></a>
</p>

Ollama has no login. Put it on the internet, and anyone who finds it can use your GPU.

llmlatch sits in front of it and lets in only the apps you name. It uses [OpenID Connect (OIDC)](https://openid.net/developers/how-connect-works/), so on Vercel and other platforms that support it there is **no API key to create, store or leak**: your app proves itself with a short-lived token that its platform signs.

<table>
<tr><th width="50%" align="left">Your app</th><th width="50%" align="left">Everyone else</th></tr>
<tr><td valign="top">

```ts
await llm.chat.completions.create({
  model: 'llama3.2',
  messages: [{ role: 'user', content: 'Hi' }],
});
// Hello! How can I help you today?
```

</td><td valign="top">

```console
$ curl https://llm.example.com
curl: (56) Unexpected TLS EOF
```

</td></tr>
</table>

## Quick start

### 1. On the machine with your LLM

```sh
curl -fsSL https://raw.githubusercontent.com/Anirban-Majumder/llmlatch/main/install.sh | sh
```

It finds your LLM server, asks where your app runs and how to reach this machine, and prints the commands and code for your setup. Works on Linux and macOS. [Other ways to install](#other-ways-to-install)

<img src="docs/assets/setup.svg" width="100%" alt="The setup wizard finds Ollama, then asks where your app runs and how it reaches this machine.">

### 2. In your app

```sh
npm install llmlatch openai @vercel/oidc
```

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

<details>
<summary><b>My app isn't on Vercel</b></summary>
<br>

`llmlatch keygen my-app` makes a key pair. The app signs its own short-lived tokens, and llmlatch only knows the public key.

```ts
import { latchFetch, signedToken } from 'llmlatch';

const llmFetch = latchFetch(signedToken({ key: process.env.LLMLATCH_KEY, audience: 'https://llm.example.com' }));
```

Fly.io, Google Cloud, GitHub Actions and AWS support OIDC like Vercel does, so they don't need a key. [Setup for each platform](docs/platforms.md)

</details>

<details>
<summary><b>I use the AI SDK, Anthropic, Gemini, Ollama's own SDK, or Python</b></summary>
<br>

Anything that accepts a custom `fetch` works the same way. For the AI SDK:

```ts
import { createOpenAICompatible } from '@ai-sdk/openai-compatible';

const ollama = createOpenAICompatible({ name: 'ollama', baseURL: 'https://llm.example.com/ollama/v1', fetch: llmFetch });
```

[Examples for every SDK, Python and curl](docs/clients.md)

</details>

> [!IMPORTANT]
> llmlatch knows that a request comes from *your app*, not whether the visitor using your app should be allowed to. Put a login or a rate limit on every route that calls a model.

## How it works

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="docs/assets/how-dark.svg">
  <img src="docs/assets/how-light.svg" width="100%" alt="Your deployed app sends a signed token and reaches the models on your machine through llmlatch. For everyone else, llmlatch closes the connection without a reply.">
</picture>

1. Your app asks its platform for an OIDC token made out to your machine. It expires by itself.
2. llmlatch checks the signature against the platform's public keys, then the expiry and which app it is. If anything is wrong, the connection closes without a reply, and the reason goes to your log.
3. Only endpoints that run a model are open. Pulling or deleting models, uploading files and changing settings are blocked, even for your own apps.
4. The token is removed before the request reaches your LLM server.

Without OIDC, your app signs the token itself with a key from `llmlatch keygen`. The rest works the same way.

## Works with

<table>
<tr><td nowrap><b>Your app on</b></td><td><a href="https://vercel.com/docs/oidc"><img src="https://cdn.simpleicons.org/vercel/000/fff" height="14" alt="">&nbsp;Vercel</a> &emsp13;<a href="https://docs.fly.io/security/openid-connect"><img src="https://cdn.simpleicons.org/flydotio/24175B/A99BF5" height="14" alt="">&nbsp;Fly.io</a> &emsp13;<a href="https://docs.cloud.google.com/docs/authentication/get-id-token"><img src="https://cdn.simpleicons.org/googlecloud" height="14" alt="">&nbsp;Google&nbsp;Cloud</a> &emsp13;<a href="https://docs.github.com/en/actions/concepts/security/openid-connect"><img src="https://cdn.simpleicons.org/githubactions/2088FF" height="14" alt="">&nbsp;GitHub&nbsp;Actions</a> &emsp13;<a href="https://docs.aws.amazon.com/IAM/latest/UserGuide/id_roles_providers_outbound.html">AWS</a> &emsp13;and, with <a href="docs/platforms.md#everything-else">a key</a>, <a href="https://railway.com">Railway</a>, a VPS or anywhere else</td></tr>
<tr><td nowrap><b>Your LLM on</b></td><td><a href="https://ollama.com"><img src="https://cdn.simpleicons.org/ollama/000/fff" height="14" alt="">&nbsp;Ollama</a> &emsp13;<a href="https://lmstudio.ai"><img src="https://cdn.simpleicons.org/lmstudio/000/fff" height="14" alt="">&nbsp;LM&nbsp;Studio</a> &emsp13;<a href="https://vllm.ai"><img src="https://cdn.simpleicons.org/vllm" height="14" alt="">&nbsp;vLLM</a> &emsp13;<a href="https://github.com/ggml-org/llama.cpp">llama.cpp</a> &emsp13;<a href="https://localai.io">LocalAI</a> &emsp13;<a href="https://www.jan.ai">Jan</a> &emsp13;<a href="https://www.litellm.ai">LiteLLM</a> &emsp13;<a href="https://github.com/maximhq/bifrost">Bifrost</a> &emsp13;or anything with an OpenAI, Anthropic or Gemini style API</td></tr>
<tr><td nowrap><b>Reached through</b></td><td><a href="https://tailscale.com/docs/features/tailscale-funnel"><img src="https://cdn.simpleicons.org/tailscale/242424/fff" height="14" alt="">&nbsp;Tailscale&nbsp;Funnel</a> &emsp13;<a href="https://developers.cloudflare.com/tunnel/"><img src="https://cdn.simpleicons.org/cloudflare" height="14" alt="">&nbsp;Cloudflare&nbsp;Tunnel</a> &emsp13;<a href="https://nginx.org"><img src="https://cdn.simpleicons.org/nginx" height="14" alt="">&nbsp;Nginx</a> &emsp13;<a href="https://caddyserver.com"><img src="https://cdn.simpleicons.org/caddy/1F88C0/4FB3E8" height="14" alt="">&nbsp;Caddy</a></td></tr>
</table>

Vercel, Fly.io, Google Cloud, GitHub Actions and AWS use OIDC. [Platforms](docs/platforms.md) has the setup for each and says which ones we have tested. Behind a home router, use [Tailscale Funnel](docs/expose.md#tailscale-funnel): it is free and needs no domain.

## Why not something simpler?

| | Open port | API key in a proxy | VPN | llmlatch |
| :-- | :-: | :-: | :-: | :-: |
| Works from serverless functions | yes | yes | rarely | **yes** |
| No secret stored in your app | yes | no | no | **yes**, with OIDC |
| Strangers get no reply | no | no | yes | **yes** |
| Models can't be pulled or deleted | no | if you set it up | no | **yes** |

If your app can join a VPN such as Tailscale, that is a fine choice. Serverless functions usually can't, because many short-lived copies run at once.

## Configure

The wizard writes this file. Add as many apps and LLM servers as you like, then run `llmlatch check`.

```yaml
audience: https://llm.example.com

apps:                                  # who may connect
  - name: my-sites
    vercel:
      team: acme
      team_id: team_xxxxxxxxxxxxxxxxxxxxxxxx
      projects: ["*"]

services:                              # what they may use
  - name: ollama
    type: ollama
    upstream: http://127.0.0.1:11434
    models: ["llama3*", "qwen3*"]
```

[Every setting](docs/configuration.md), including rate limits, more endpoints, and keys for gateways.

## Other ways to install

<table>
<tr><td nowrap><b>Docker</b></td><td><code>ghcr.io/anirban-majumder/llmlatch</code> (<a href="docs/configuration.md#docker">example</a>)</td></tr>
<tr><td nowrap><b>Go</b></td><td><code>go install github.com/Anirban-Majumder/llmlatch@latest</code></td></tr>
<tr><td nowrap><b>Windows</b></td><td><a href="https://github.com/Anirban-Majumder/llmlatch/releases/latest">Download the zip</a></td></tr>
<tr><td nowrap><b>A server</b></td><td><a href="packaging/llmlatch.service">Locked-down systemd service</a></td></tr>
</table>

To update, run the install command again. To remove it, run `llmlatch service uninstall`, then delete the binary and the folder with the file that `llmlatch where` prints.

## Questions

<details>
<summary><b>My app can't connect. Why?</b></summary>
<br>

A refused app only sees a connection error. Look for `dropped` in the llmlatch log: it says which check failed. `llmlatch check` tests the config, the login providers and your LLM servers.

</details>

<details>
<summary><b>How is a token better than an API key?</b></summary>
<br>

A key works for anyone who has it, until you notice and change it. A token expires within hours, is issued to one app, and only works on your machine.

</details>

<details>
<summary><b>Can a website or mobile app call it directly?</b></summary>
<br>

No. Anything inside them can be copied by their users. Call it from your backend.

</details>

<details>
<summary><b>What does it not protect against?</b></summary>
<br>

A compromised app, a public route in your app that anyone can use, and large floods of traffic. [The full list](docs/security.md#what-it-does-not-protect-against)

</details>

## Contributing

Issues and pull requests are welcome, and so are reports like "it works on my platform". Start with [CONTRIBUTING.md](CONTRIBUTING.md). Please report vulnerabilities [privately](SECURITY.md).

Released under the [MIT license](LICENSE).
