# Making your machine reachable

llmlatch listens on `127.0.0.1:8484`. Your app needs an HTTPS address that leads there.

| | Works behind a home router | Needs a domain | A refused caller sees |
| --- | --- | --- | --- |
| [Tailscale Funnel](#tailscale-funnel) | yes | no | a closed connection |
| [Cloudflare Tunnel](#cloudflare-tunnel) | yes | yes | Cloudflare's error page |
| [Nginx](#nginx) or [Caddy](#caddy) | with a public IP or port forwarding | yes | a closed connection |

Whichever you choose, use the resulting URL as `audience` in the config, and never forward a port to the LLM server itself.

## Tailscale Funnel

Install [Tailscale](https://tailscale.com/download), log in, then:

```sh
sudo tailscale funnel --bg --tls-terminated-tcp=443 tcp://127.0.0.1:8484
```

On a Mac, leave out `sudo`. With the App Store version, use `/Applications/Tailscale.app/Contents/MacOS/Tailscale` instead of `tailscale`.

The first time, Tailscale shows a link to turn Funnel on for your account. Your URL is `https://<machine>.<tailnet>.ts.net`; `tailscale funnel status` shows it. It can take up to ten minutes before the address works everywhere.

`--tls-terminated-tcp` lets llmlatch close connections itself. A plain `tailscale funnel 8484` works too, but refused callers then get an error page.

Funnel only offers ports 443, 8443 and 10000, and Tailscale limits its bandwidth. That is plenty for text.

## Cloudflare Tunnel

Create a [tunnel](https://developers.cloudflare.com/cloudflare-one/connections/connect-networks/) and add a public hostname with the service `http://127.0.0.1:8484`.

Two limits matter for LLMs:

- Cloudflare gives up with error 524 when an answer doesn't start within about two minutes. Stream answers, and keep a large model loaded.
- The temporary addresses from `cloudflared tunnel --url` can't stream answers from OpenAI and Anthropic style APIs. Use a tunnel with a hostname.

## Nginx

Set `on_deny: "444"` in the llmlatch config, and include [packaging/nginx.conf](../packaging/nginx.conf) in your HTTPS server block. The file explains itself. The important parts are `proxy_buffering off`, so answers stream, and the `error_page 444` rule, which turns a refusal into a closed connection.

## Caddy

Set `on_deny: "444"` in the llmlatch config, and use [packaging/Caddyfile](../packaging/Caddyfile). Caddy gets the certificate by itself.

## Is it working?

A stranger should get no response at all:

```sh
curl https://llm.example.com/ollama/v1/models
```

To see it work without your app, make a key for yourself with `llmlatch keygen my-laptop`, add the entry it prints to `apps`, restart llmlatch, and then:

```sh
export LLMLATCH_KEY=...   # the secret that keygen printed
curl https://llm.example.com/ollama/v1/models \
  -H "Authorization: Bearer $(llmlatch token --audience https://llm.example.com)"
```
