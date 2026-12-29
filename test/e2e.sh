#!/usr/bin/env bash
# Does what a new user does: installs a release, runs the wizard, starts the
# background service and calls the model. It changes the machine it runs on, so
# use CI or a virtual machine.
#
#   test/e2e.sh DIST [--sdk]
#
# DIST is the output of "goreleaser release --snapshot". --sdk also tests the
# SDKs and the Python example, against a real Ollama with the smollm2:135m model.
set -euo pipefail

dist=$(cd "$1" && pwd)
sdk=${2:-}
root=$(cd "$(dirname "$0")/.." && pwd)
tmp=$(mktemp -d)
pids=()
cleanup() {
    for pid in "${pids[@]}"; do kill "$pid" 2>/dev/null || true; done
    rm -rf "$tmp"
}
trap cleanup EXIT

step() { printf '\n== %s\n' "$*"; }
fail() {
    echo "FAILED: $*" >&2
    llmlatch service status >&2 || true
    exit 1
}
wait_for() {
    for _ in $(seq 60); do
        # Exit code 52 is a connection that closed without a response: llmlatch.
        code=0
        curl -s -o /dev/null "$1" || code=$?
        if [ "$code" = 0 ] || [ "$code" = 52 ]; then return; fi
        sleep 0.5
    done
    fail "nothing answers at $1"
}

step "Serve the release files"
cp "$dist"/*.tar.gz "$dist"/checksums.txt "$tmp"
(cd "$tmp" && exec python3 -m http.server 9911 --bind 127.0.0.1 >/dev/null 2>&1) &
pids+=($!)
wait_for http://127.0.0.1:9911/
archive=$(basename "$(find "$tmp" -name 'llmlatch_*_linux_amd64.tar.gz')")
version=${archive#llmlatch_}
export LLMLATCH_VERSION=${version%_linux_amd64.tar.gz} LLMLATCH_BASE_URL=http://127.0.0.1:9911 LLMLATCH_BIN=$HOME/.local/bin
export PATH=$LLMLATCH_BIN:$PATH

if [ -z "$sdk" ]; then
    python3 "$root/test/fake-ollama.py" &
    pids+=($!)
fi
wait_for http://127.0.0.1:11434/api/version

step "The installer refuses a file that was tampered with"
mv "$tmp/checksums.txt" "$tmp/good.txt"
sed 's/^[0-9a-f]\{8\}/00000000/' "$tmp/good.txt" >"$tmp/checksums.txt"
if sh <"$root/install.sh"; then fail "it was installed anyway"; fi
[ ! -e "$LLMLATCH_BIN/llmlatch" ] || fail "it left a file behind"
mv "$tmp/good.txt" "$tmp/checksums.txt"

step "Install"
sh <"$root/install.sh"
llmlatch version

step "Set up"
# The answers: the server it found, "anywhere else", a name, Tailscale (which this
# PATH hides), and the URL.
printf '1\n3\ne2e\n1\nhttp://127.0.0.1:8484\n' | PATH=$LLMLATCH_BIN:/usr/bin:/bin llmlatch init | tee "$tmp/init.txt"
LLMLATCH_KEY=$(grep -Eo 'e2e\.[A-Za-z0-9_-]{50,}' "$tmp/init.txt")
export LLMLATCH_KEY
config=$(llmlatch where)
audience=$(sed -n 's/^audience: "\(.*\)"$/\1/p' "$config")
llmlatch check

step "Run in the background"
llmlatch service install
base=http://127.0.0.1:8484
wait_for $base/

step "Installing it again restarts it"
llmlatch service install

step "It says so when it can't start"
# Take the port away from it, like another program would.
cp "$config" "$tmp/working.yaml"
sed 's/8484/9911/' "$tmp/working.yaml" >"$config"
if llmlatch service install 2>"$tmp/error.txt"; then fail "it claimed to work on a port that is in use"; fi
grep -q "another program is using" "$tmp/error.txt" || fail "$(cat "$tmp/error.txt")"
cp "$tmp/working.yaml" "$config"
llmlatch service install

step "Strangers get no response"
for args in "" "-H Authorization:Bearer.x" "-H X-Api-Key:sk-1234"; do
    code=0
    # shellcheck disable=SC2086 # the arguments are meant to be split
    curl -s $args $base/ollama/api/tags || code=$?
    [ "$code" = 52 ] || fail "curl $args exited with $code instead of 52"
done

step "The app gets in, but only to models"
token=$(llmlatch token --audience "$audience")
status() { curl -s -o "$tmp/body" -w '%{http_code}' -H "Authorization: Bearer $token" "$@"; }
[ "$(status $base/ollama/v1/models)" = 200 ] || fail "$(cat "$tmp/body")"
grep -q smollm2 "$tmp/body" || fail "the model list is wrong: $(cat "$tmp/body")"
[ "$(status -d '{}' $base/ollama/api/pull)" = 404 ] || fail "pulling models is possible"
[ "$(status -X DELETE -d '{}' $base/ollama/api/delete)" = 404 ] || fail "deleting models is possible"

if [ -n "$sdk" ]; then
    export LLMLATCH_AUDIENCE=$audience
    step "JavaScript SDKs"
    (cd "$root/test/sdk" && npm install --no-audit --no-fund --silent && node run.mjs)
    step "The Python example in the documentation"
    # shellcheck disable=SC2016 # those are Markdown fences, not commands
    sed -n '/^```python$/,/^```$/p' "$root/docs/clients.md" | sed '/^```/d' |
        sed "s#https://llm.example.com/ollama#$base/ollama#; s#https://llm.example.com#$audience#" >"$tmp/app.py"
    cat >>"$tmp/app.py" <<'PY'
answer = llm.chat.completions.create(model="smollm2:135m", messages=[{"role": "user", "content": "Say hello"}])
assert answer.choices[0].message.content
print("ok   Python:", answer.choices[0].message.content[:60].replace("\n", " "))
PY
    python3 -m venv "$tmp/venv"
    "$tmp/venv/bin/pip" install --quiet openai 'pyjwt[crypto]'
    "$tmp/venv/bin/python" "$tmp/app.py"
fi

if [ -n "${ACTIONS_ID_TOKEN_REQUEST_URL:-}" ]; then
    step "GitHub's built-in identity"
    cp "$config" "$tmp/config.yaml"
    github_status() {
        awk -v repo="$1" '{ print } /^apps:/ {
            print "  - name: workflow\n    oidc:\n      issuer: https://token.actions.githubusercontent.com"
            print "      claims:\n        repository: " repo
        }' "$tmp/config.yaml" >"$config"
        llmlatch service install >/dev/null
        wait_for $base/
        curl -s -o "$tmp/body" -w '%{http_code}' -H "Authorization: Bearer $github_token" $base/ollama/v1/models || true
    }
    github_token=$(curl -s -H "Authorization: Bearer $ACTIONS_ID_TOKEN_REQUEST_TOKEN" \
        "$ACTIONS_ID_TOKEN_REQUEST_URL&audience=$audience" | jq -r .value)
    [ "$(github_status "$GITHUB_REPOSITORY")" = 200 ] || fail "this repository was refused"
    [ "$(github_status someone/else)" = 000 ] || fail "another repository's rule let us in"
    cp "$tmp/config.yaml" "$config"
    echo "ok   only the right repository gets in"
fi

step "Update in place, and keep the config"
sh <"$root/install.sh" | tee "$tmp/update.txt"
grep -q "Keeping your config" "$tmp/update.txt" || fail "the config was not kept"

step "Remove"
llmlatch service uninstall
code=0
curl -s $base/ || code=$?
[ "$code" = 7 ] || fail "it is still running"
rm -rf "$LLMLATCH_BIN/llmlatch" "$(dirname "$config")"
printf '\nEverything works.\n'
