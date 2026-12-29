# Configuration

llmlatch reads one YAML file. `llmlatch where` prints its location, and `--config` or `LLMLATCH_CONFIG` changes it. Restart llmlatch after a change. Unknown settings are errors, and so are settings without a value, such as a list whose last entry is commented out.

[config.example.yaml](../config.example.yaml) is a complete example.

## Top level

| Setting | Default | |
| --- | --- | --- |
| `listen` | `127.0.0.1:8484` | Where llmlatch listens. It speaks plain HTTP, so keep it on this machine and put a [tunnel or reverse proxy](expose.md) in front. |
| `audience` | required | The name your apps ask for tokens for. Use this machine's public URL. It must be unique to your machine, so that a token made for another service doesn't work here. |
| `on_deny` | `close` | `close` closes the connection of a refused caller. Use `"444"` behind [Nginx or Caddy](expose.md#nginx), which then do the closing. |
| `health` | off | A second address, such as `127.0.0.1:8485`, that serves `/healthz`. It is separate because everything on `listen` may be public. |

## `apps`: who may connect

Each app has a `name` and exactly one of these:

**`vercel`**

| Setting | Default | |
| --- | --- | --- |
| `team`, `team_id` | required | Both are in Vercel under Team Settings, General. The ID matters because a slug can be renamed and then taken by someone else. |
| `projects` | required | Project names or IDs, or `["*"]` for every project in the team. IDs survive a rename. |
| `environments` | `[production]` | Any of `production`, `preview`, `development` and your custom environments. `development` is for tokens from `vercel env pull`. |

**`oidc`**, for any platform with OpenID Connect. [Values for common platforms](platforms.md)

| Setting | |
| --- | --- |
| `issuer` | The `iss` claim of the platform's tokens. |
| `claims` | Claims the token must have. A list means any of these values. Required, because one issuer often serves every customer of a platform. |

**`public_key`**, for everything else. `llmlatch keygen NAME` prints the entry for the config and the secret for the app.

## `services`: what they may use

| Setting | Default | |
| --- | --- | --- |
| `name` | required | |
| `type` | required | `openai`, `ollama`, `anthropic`, `gemini` or `custom`. It decides which endpoints are shared. |
| `path` | `/<name>` | The public path. A service at `/ollama` answers at `https://<your URL>/ollama/v1/chat/completions`. |
| `upstream` | required | The LLM server, without `/v1`. |
| `models` | all | Models to share, such as `["llama3*"]`. `*` matches anything, and `llama3` also means `llama3:latest`. |
| `apps` | all | Only these apps may use the service. |
| `key_file`, `key_env` | none | The LLM server's own API key, from a file or an environment variable. |
| `allow` | none | More endpoints to share, such as `"POST /v1/rerank"` or `"GET /files/*"`. |
| `forward_headers` | none | More request headers to pass on. |

### Shared endpoints

| Type | Endpoints |
| --- | --- |
| `openai` | `/v1/` `chat/completions`, `completions`, `responses`, `embeddings`, `images/generations`, `audio/speech`, `audio/transcriptions`, `models` |
| `ollama` | `/api/` `chat`, `generate`, `embed`, `embeddings`, `show`, `tags`, `version`; `/v1/` `chat/completions`, `completions`, `responses`, `embeddings`, `messages`, `models` |
| `anthropic` | `/v1/` `messages`, `messages/count_tokens`, `models` |
| `gemini` | `/v1beta/models/<model>:` and `/v1/models/<model>:` `generateContent`, `streamGenerateContent`, `embedContent`, `batchEmbedContents`, `countTokens` |
| `custom` | only what `allow` lists |

WebSocket APIs, such as realtime voice, are not supported.

With `models` set, requests have to be JSON, so `audio/transcriptions` is refused. Lists of models still show the names of all of them.

### Sharing a gateway

LiteLLM, Bifrost and similar gateways can reach many paid providers. Give llmlatch its own key in the gateway, limited to what your apps need, and set it as `key_file`. `models` works too, but the gateway's own limits are the stronger protection, because gateways accept extra fields that change where a request goes. llmlatch refuses the ones it knows, such as `fallbacks`.

## `limits`

They apply to each app separately, and to each project of a `vercel` app. `0` means unlimited.

| Setting | Default | |
| --- | --- | --- |
| `requests_per_minute` | `0` | |
| `burst` | same as `requests_per_minute` | How many may arrive at once before the rate applies. |
| `concurrent` | `0` | Requests running at the same time. Useful for a single GPU. |
| `max_body_mb` | `32` | |

An answer has to start within 10 minutes, and can then take as long as it needs. Stream long answers.

## Running in the background

`llmlatch service install` runs it as your user: with systemd on Linux, where it starts with the machine, and with launchd on macOS, where it starts when you log in. Run the same command again after changing the config or updating. It cannot see variables from your shell, so use `key_file` instead of `key_env`.

For a server, [packaging/llmlatch.service](../packaging/llmlatch.service) is a system service that is isolated much further. A Mac that nobody logs in to needs a [LaunchDaemon](https://developer.apple.com/library/archive/documentation/MacOSX/Conceptual/BPSystemStartup/Chapters/CreatingLaunchdJobs.html) that runs `llmlatch serve`.

## Docker

Create the config first. This runs the setup wizard and writes `config.yaml` to the current folder:

```sh
docker run -it --rm --user "$(id -u):$(id -g)" -v "$PWD:/config" ghcr.io/anirban-majumder/llmlatch \
  init --config /config/config.yaml --listen 0.0.0.0:8484 --server http://host.docker.internal:11434
```

Skip the steps it prints for starting llmlatch, and run this instead:

```sh
docker run -d --name llmlatch --restart unless-stopped \
  --user "$(id -u):$(id -g)" \
  -p 127.0.0.1:8484:8484 \
  --add-host host.docker.internal:host-gateway \
  -v "$PWD:/config:ro" -e LLMLATCH_CONFIG=/config/config.yaml \
  ghcr.io/anirban-majumder/llmlatch
```

`host.docker.internal` is your machine. On Linux, the LLM server must also listen on the Docker network; for Ollama, set `OLLAMA_HOST=0.0.0.0` and keep port 11434 closed in your firewall. If the server needs a key, save it next to the config and set `key_file: /config/ollama.key`.
