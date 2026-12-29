# Platforms

| Platform | How it proves itself | Tested by us |
| --- | --- | --- |
| [Vercel](#vercel) | built-in identity | yes |
| [Fly.io](#flyio) | built-in identity | no |
| [Google Cloud](#google-cloud) | built-in identity | no |
| [GitHub Actions](#github-actions) | built-in identity | yes |
| [AWS](#aws) | built-in identity | no |
| [Everything else](#everything-else) | a key from `llmlatch keygen` | yes |

The untested ones follow each platform's documentation and use the same code as Vercel. If you try one, please [tell us how it went](https://github.com/Anirban-Majumder/llmlatch/issues).

In the examples, `AUDIENCE` is the `audience` in your llmlatch config, and `getToken` goes into `latchFetch(getToken)`.

## Vercel

```yaml
- name: my-sites
  vercel:
    team: acme
    team_id: team_xxxxxxxxxxxxxxxxxxxxxxxx
    projects: ["*"]
```

See [clients](clients.md) for the code. For local development, add `development` to `environments`, then run `vercel link` and `vercel env pull`. That token lasts 12 hours.

## Fly.io

```yaml
- name: my-fly-app
  oidc:
    issuer: https://oidc.fly.io/<org-slug>
    claims:
      app_name: my-app
```

```js
import http from 'node:http';

const getToken = () => new Promise((resolve, reject) => {
  const options = { socketPath: '/.fly/api', path: '/v1/tokens/oidc', method: 'POST', headers: { 'Content-Type': 'application/json' } };
  const request = http.request(options, (response) => {
    let body = '';
    response.on('data', (chunk) => { body += chunk; });
    response.on('end', () => (response.statusCode === 200 ? resolve(body.trim()) : reject(new Error(body))));
  });
  request.on('error', reject);
  request.end(JSON.stringify({ aud: AUDIENCE }));
});
```

The app's user must be allowed to open `/.fly/api`. [Fly.io's documentation](https://docs.fly.io/security/openid-connect)

## Google Cloud

For Cloud Run, Compute Engine and others with a service account. Use the account's numeric unique ID, which is never reused:

```yaml
- name: my-cloud-run-app
  oidc:
    issuer: https://accounts.google.com
    claims:
      sub: "107517467455664443765"
```

```js
const getToken = async () => {
  const url = 'http://metadata.google.internal/computeMetadata/v1/instance/service-accounts/default/identity?audience=';
  const response = await globalThis.fetch(url + encodeURIComponent(AUDIENCE), { headers: { 'Metadata-Flavor': 'Google' } });
  if (!response.ok) throw new Error(await response.text());
  return response.text();
};
```

[Google's documentation](https://docs.cloud.google.com/run/docs/securing/service-identity)

## GitHub Actions

```yaml
- name: my-workflows
  oidc:
    issuer: https://token.actions.githubusercontent.com
    claims:
      repository: acme/my-repo
      ref: refs/heads/main
```

Without `ref`, workflows on every branch get in. The job needs `permissions: { id-token: write }`:

```sh
TOKEN=$(curl -s -H "Authorization: Bearer $ACTIONS_ID_TOKEN_REQUEST_TOKEN" \
  "$ACTIONS_ID_TOKEN_REQUEST_URL&audience=$AUDIENCE" | jq -r .value)
```

[GitHub's documentation](https://docs.github.com/en/actions/reference/security/oidc)

## AWS

Turn on [outbound identity federation](https://docs.aws.amazon.com/IAM/latest/UserGuide/id_roles_providers_outbound.html) for your account, which gives you its issuer URL, and allow the role to call `sts:GetWebIdentityToken`.

```yaml
- name: my-lambda
  oidc:
    issuer: <your account's issuer URL>
    claims:
      sub: arn:aws:iam::123456789012:role/my-lambda
```

```js
import { GetWebIdentityTokenCommand, STSClient } from '@aws-sdk/client-sts';

const sts = new STSClient({ region: process.env.AWS_REGION }); // the global endpoint does not offer this
const getToken = async () => {
  const command = new GetWebIdentityTokenCommand({ Audience: [AUDIENCE], SigningAlgorithm: 'RS256', DurationSeconds: 300 });
  return (await sts.send(command)).WebIdentityToken;
};
```

## Another platform with OpenID Connect

You need the token's `iss` claim, and a claim that only your app has. If you are not sure which, start with a guess such as `sub: x` and call llmlatch once: the log line `dropped` shows the real value.

## Everything else

```sh
llmlatch keygen my-vps
```

This prints a `public_key` entry for the llmlatch config, and a secret that you give your app as `LLMLATCH_KEY`. The app uses it to sign a new token every few minutes, so the secret itself is never sent. Create one key per app, so you can remove one without touching the others.
