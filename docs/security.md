# Security

## What happens to a request

1. **Token.** llmlatch checks the signature against the platform's public keys, or the app's `public_key`, and then the expiry, issuer and audience.
2. **App.** The claims in the token must match an entry in `apps`.
3. **Service and endpoint.** The path must belong to a service this app may use, and to an endpoint that runs a model.
4. **Model, size and limits.**
5. **Forwarding.** The caller's token is removed, the LLM server's own key is added, and only a short list of headers is passed on in each direction.

If step 1 or 2 fails, the connection closes without a response. After that the caller is a known app, so it gets a normal error message.

## What it protects against

- Strangers and scanners that find your address
- Leaked API keys: on platforms with built-in identity there is none, and tokens expire on their own
- Tokens made for another service, or by another customer of the same platform
- Your own app, if it is tricked into calling an endpoint that manages the server

## What it does not protect against

- **Visitors of your app.** If a public route of your app calls a model, so can everyone, through your app. Add a login or a rate limit there, and use `limits` here as a second line.
- **A compromised app or platform account.** Whoever controls your app, or can deploy to it, can use the models it may use.
- **A stolen token, for as long as it lasts.** Tokens can be used more than once until they expire: two hours on Vercel, minutes with `llmlatch keygen`. HTTPS keeps them private on the way.
- **A stolen `LLMLATCH_KEY`.** Remove its entry from the config and create a new one.
- **Flooding.** Refusing a caller is cheap but not free. For protection against large attacks, put a service such as Cloudflare in front.
- **Prompt injection, or anything else inside a request.** llmlatch doesn't look at prompts.

A refused caller can still tell that *something* answers at your address, because the HTTPS connection is set up before the token arrives. A request that isn't valid HTTP gets a generic error from the web server in front, or from Go.

In the log, `x_real_ip` is what the request claims. It is only reliable if your own reverse proxy sets that header, as the Nginx and Caddy examples do.

## Reporting a vulnerability

See [SECURITY.md](../SECURITY.md).
