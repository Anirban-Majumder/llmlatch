#!/bin/sh
# Tests install.sh in the situations people really have. Run it as root in a
# throwaway container:
#
#   docker run --rm -v "$PWD:/src:ro" debian:stable-slim sh /src/test/install.sh
#
# /src/dist must hold the output of "goreleaser release --snapshot".
set -eu

if command -v apt-get >/dev/null; then
    apt-get update -qq && apt-get install -y -qq curl sudo >/dev/null 2>&1
    useradd -m user
else
    apk add -q curl sudo
    adduser -D user
fi

archive=$(basename "$(ls /src/dist/llmlatch_*_linux_amd64.tar.gz)")
version=${archive#llmlatch_}
export LLMLATCH_VERSION="${version%_linux_amd64.tar.gz}" LLMLATCH_BASE_URL=file:///src/dist

check() {
    if [ "$2" = "$3" ]; then echo "ok   $1"; else echo "FAIL $1: got '$3', want '$2'"; exit 1; fi
}
as_user() { sudo -H -u user --preserve-env=LLMLATCH_VERSION,LLMLATCH_BASE_URL env PATH="$1" sh -c "sh </src/install.sh 2>&1; echo \"exit \$?\""; }
has() { case $1 in *"$2"*) echo yes ;; *) echo "no: $1" ;; esac; }
usual=/usr/local/bin:/usr/bin:/bin

out=$(as_user "$usual")
check "a user gets it in their home" "user" "$(stat -c %U /home/user/.local/bin/llmlatch)"
check "and commands that work without PATH" yes "$(has "$out" "Next: /home/user/.local/bin/llmlatch init")"
check "and is told about PATH last" yes "$(has "$(echo "$out" | tail -2)" "add this to your shell profile")"
rm /home/user/.local/bin/llmlatch

out=$(sh </src/install.sh)
check "root's copy belongs to root" "root:root 755" "$(stat -c '%U:%G %a' /usr/local/bin/llmlatch)"
check "root can set it up" yes "$(has "$out" "Next: llmlatch init")"

out=$(as_user "$usual")
check "a user can't add a second copy" yes "$(has "$out" "Update it with: ")"
check "which is an error" yes "$(has "$out" "exit 1")"
check "and changes nothing" no "$([ -e /home/user/.local/bin/llmlatch ] && echo yes || echo no)"

out=$(SUDO_USER=user sh </src/install.sh)
check "sudo updates in place" yes "$(has "$out" "Installed /usr/local/bin/llmlatch")"
check "but leaves the setup to the user" yes "$(has "$out" "Next, without sudo: llmlatch init")"

mkdir -p /opt/tools && mv /usr/local/bin/llmlatch /opt/tools/ && chown -R user /opt/tools
as_user "/opt/tools:$usual" >/dev/null
check "an update stays where it was" "user no" "$(stat -c %U /opt/tools/llmlatch) $([ -e /home/user/.local/bin/llmlatch ] && echo yes || echo no)"
check "nothing is left in /tmp" "" "$(ls -d /tmp/tmp.* 2>/dev/null || true)"
