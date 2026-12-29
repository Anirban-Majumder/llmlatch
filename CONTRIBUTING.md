# Contributing

Bug reports, platform reports ("it works on X") and pull requests are welcome. For a larger change, please open an issue first.

## Setup

You need Go; the right version is downloaded automatically. Node.js is needed for the client, and Nginx for the tests that use it.

```sh
go test -race ./...            # includes tests behind a real Nginx, if it is installed
(cd client && npm test)
go run . serve --config config.yaml
```

`test/install.sh` tests the installer, and is meant for a throwaway container. `test/e2e.sh` installs a release build, runs it as a background service and calls it like an app would. It changes the machine it runs on, so leave it to CI or use a virtual machine.

## Where things are

| | |
| --- | --- |
| `internal/identity` | checks tokens and decides which app is calling |
| `internal/proxy` | decides what the app may reach, and forwards it |
| `internal/config` | the config file |
| `internal/setup` | the wizard and the background service |
| `client` | the npm package |

## Guidelines

- A caller that fails a check must never learn why. The reason goes to the log.
- New endpoints are added to a list, never opened with a wildcard, and never if they manage the server.
- Security-relevant changes need a test that fails without them.
- Keep dependencies few. The client has none.

## Releasing

1. Set the version in `client/package.json` and merge it.
2. Push the matching tag, such as `v0.2.0`. GitHub Actions builds the binaries and the Docker image.
3. Run `npm publish` in `client`.
