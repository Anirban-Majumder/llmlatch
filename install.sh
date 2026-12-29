#!/bin/sh
# Installs llmlatch, then starts the setup wizard.
#
#   curl -fsSL https://raw.githubusercontent.com/Anirban-Majumder/llmlatch/main/install.sh | sh
#
# Options, as environment variables:
#   LLMLATCH_VERSION   a version such as 0.1.0 (default: the latest)
#   LLMLATCH_BIN       where to put the binary (default: where it already is, or
#                      /usr/local/bin if that is writable, otherwise ~/.local/bin)
#   LLMLATCH_NO_INIT   set to 1 to skip the wizard
#   LLMLATCH_BASE_URL  download from here instead of GitHub
set -eu

repo=Anirban-Majumder/llmlatch

fail() { echo "llmlatch install: $*" >&2; exit 1; }

main() {
    command -v curl >/dev/null || fail "curl is required"
    command -v tar >/dev/null || fail "tar is required"

    case $(uname -s) in
        Linux) os=linux ;;
        Darwin) os=darwin ;;
        *) fail "this script supports Linux and macOS; for Windows, download the zip from https://github.com/$repo/releases" ;;
    esac
    case $(uname -m) in
        x86_64 | amd64) arch=amd64 ;;
        aarch64 | arm64) arch=arm64 ;;
        *) fail "there is no build for $(uname -m); try: go install github.com/$repo@latest" ;;
    esac

    version=${LLMLATCH_VERSION:-}
    version=${version#v}
    if [ -z "$version" ]; then
        # The "latest" page redirects to the newest tag, without API rate limits.
        latest=$(curl -fsSLI -o /dev/null -w '%{url_effective}' "https://github.com/$repo/releases/latest") || fail "could not look up the latest version"
        version=${latest##*/v}
        case $version in [0-9]*) ;; *) fail "could not find a release at https://github.com/$repo/releases" ;; esac
    fi
    base=${LLMLATCH_BASE_URL:-https://github.com/$repo/releases/download/v$version}
    file=llmlatch_${version}_${os}_${arch}.tar.gz

    # Update an existing copy where it is; a second one would only confuse.
    bin=${LLMLATCH_BIN:-}
    if [ -z "$bin" ] && old=$(command -v llmlatch); then
        bin=$(dirname "$old")
        [ -w "$bin" ] || fail "llmlatch is already in $bin, which you can't write to. Update it with: curl -fsSL https://raw.githubusercontent.com/$repo/main/install.sh | sudo sh"
    fi
    if [ -z "$bin" ]; then
        if [ -d /usr/local/bin ] && [ -w /usr/local/bin ]; then bin=/usr/local/bin; else bin=$HOME/.local/bin; fi
    fi

    tmp=$(mktemp -d)
    trap 'rm -rf "$tmp"' EXIT
    trap 'exit 130' INT
    trap 'exit 143' TERM
    echo "Downloading llmlatch $version for $os/$arch..."
    curl -fsSL -o "$tmp/$file" "$base/$file" || fail "could not download $base/$file"
    curl -fsSL -o "$tmp/checksums.txt" "$base/checksums.txt" || fail "could not download the checksums"

    want=$(awk -v f="$file" '$2 == f { print $1 }' "$tmp/checksums.txt")
    if command -v sha256sum >/dev/null; then
        got=$(sha256sum "$tmp/$file" | cut -d' ' -f1)
    else
        got=$(shasum -a 256 "$tmp/$file" | cut -d' ' -f1)
    fi
    [ -n "$want" ] && [ "$want" = "$got" ] || fail "the checksum does not match; nothing was installed"
    # As root, tar would keep the owner from the machine that built the archive.
    tar --no-same-owner -xzf "$tmp/$file" -C "$tmp" llmlatch

    mkdir -p "$bin"
    # A rename also works while the old version is running.
    mv "$tmp/llmlatch" "$bin/.llmlatch.new"
    chmod 755 "$bin/.llmlatch.new"
    mv -f "$bin/.llmlatch.new" "$bin/llmlatch"
    echo "Installed $bin/llmlatch"

    run=llmlatch
    path_hint=
    case ":$PATH:" in
        *":$bin:"*) ;;
        *)
            run=$bin/llmlatch
            path_hint="To type just \"llmlatch\", add this to your shell profile: export PATH=\"$bin:\$PATH\""
            ;;
    esac

    config=$("$bin/llmlatch" where)
    if [ -e "$config" ]; then
        echo "Keeping your config at $config"
        if [ -e /etc/systemd/system/llmlatch.service ]; then
            echo "Restart it with: sudo systemctl restart llmlatch"
        else
            echo "If it runs in the background, restart it with: $run service install"
        fi
    elif [ "$(id -u)" = 0 ] && [ -n "${SUDO_USER:-}" ]; then
        # The config and the background service belong to the user, not to root.
        echo "Next, without sudo: $run init"
    elif [ "${LLMLATCH_NO_INIT:-}" != 1 ] && [ -t 1 ] && (: </dev/tty) 2>/dev/null; then
        # The script itself arrives on stdin, so ask the terminal directly.
        "$bin/llmlatch" init </dev/tty
    else
        echo "Next: $run init"
    fi
    [ -z "$path_hint" ] || echo "$path_hint"
}

# Nothing runs until the whole script has arrived.
main
