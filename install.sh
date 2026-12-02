#!/bin/sh
set -eu

usage() {
    printf '%s\n' 'Usage: sh install.sh [BRANCH_OR_TAG]' \
        '       sh install.sh start'
}

fail() {
    printf '%s\n' "$*" >&2
    exit 1
}

case ${1:-} in
    -h|--help) usage; exit 0 ;;
    start) [ "$#" -eq 1 ] || { usage >&2; exit 2; } ;;
    -*) usage >&2; exit 2 ;;
    *) [ "$#" -le 1 ] || { usage >&2; exit 2; } ;;
esac

[ "$(uname -s)" = Linux ] || fail 'Installation requires Linux with systemd.'
[ "$(id -u)" -eq 0 ] || fail 'Run this command as root.'
command -v systemctl >/dev/null 2>&1 || fail 'systemctl not found.'
[ -d /run/systemd/system ] || fail 'systemd is not running.'

app=/opt/duty-bot

start_service() {
    [ ! -L "$app" ] || fail "Refusing to use a symlink: $app"
    for name in config.json .env; do
        [ ! -L "$app/$name" ] && [ -f "$app/$name" ] && [ -s "$app/$name" ] ||
            fail "Prepare a nonempty regular file at $app/$name."
    done
    chown root:duty-bot "$app/config.json"
    chmod 0640 "$app/config.json"
    chown root:root "$app/.env"
    chmod 0600 "$app/.env"
    systemctl restart duty-bot.service
    systemctl is-active --quiet duty-bot.service
    systemctl enable duty-bot.service
}

if [ "${1:-}" = start ]; then
    start_service
    exit 0
fi

repo=https://github.com/FawkesguyD/que.git
ref=${1:-}
go_version=1.26.11
case $(uname -m) in
    x86_64) arch=amd64; sha=9849f4e04ee35303714e34fbc3ac8ab44ea3e448a95aa182f91e3b9b79c710ec ;;
    aarch64|arm64) arch=arm64; sha=6c2f29b458b5add0835f18b776f69c8881a6d88428f1484a6da55755e620757e ;;
    *) fail 'Supported architectures: amd64, arm64.' ;;
esac

set -- ca-certificates curl tar gzip
if ! command -v git >/dev/null 2>&1; then
    set -- "$@" git
fi

if command -v apt-get >/dev/null 2>&1; then
    apt-get update
    DEBIAN_FRONTEND=noninteractive apt-get install -y --no-install-recommends "$@" passwd
elif command -v dnf >/dev/null 2>&1; then
    dnf install -y "$@" shadow-utils
else
    fail 'Supported package managers: apt-get, dnf.'
fi
command -v git >/dev/null 2>&1 || fail 'Git is required to download the repository.'

tmp=$(mktemp -d)
trap 'rm -rf -- "$tmp"' 0
trap 'exit 1' HUP INT TERM
source_dir=$tmp/source
if [ -n "$ref" ]; then
    git clone --depth 1 --branch "$ref" -- "$repo" "$source_dir"
else
    git clone --depth 1 -- "$repo" "$source_dir"
fi

archive=go$go_version.linux-$arch.tar.gz
curl -q --proto '=https' --proto-redir '=https' --fail --silent --show-error --location \
    "https://dl.google.com/go/$archive" -o "$tmp/$archive"
(cd "$tmp" && printf '%s  %s\n' "$sha" "$archive" | sha256sum -c - && tar -xzf "$archive")
(
    cd "$source_dir"
    CGO_ENABLED=0 GOTOOLCHAIN=local GOENV=off GOTELEMETRY=off GOWORK=off \
        GOPATH="$tmp/gopath" GOCACHE="$tmp/cache" \
        "$tmp/go/bin/go" build -mod=readonly -trimpath -o "$tmp/duty-bot" ./cmd/duty-bot
)

getent group duty-bot >/dev/null || groupadd --system duty-bot
getent passwd duty-bot >/dev/null || useradd --system --gid duty-bot \
    --home-dir /var/lib/duty-bot --no-create-home --shell /usr/sbin/nologin duty-bot

[ ! -L "$app" ] || fail "Refusing to install into a symlink: $app"
install -d -o root -g duty-bot -m 0750 "$app"
install -o root -g duty-bot -m 0750 "$tmp/duty-bot" "$app/duty-bot"
install -o root -g duty-bot -m 0640 "$source_dir/config.example.json" "$app/config.example.json"
install -o root -g root -m 0600 "$source_dir/.env.example" "$app/.env.example"
install -o root -g root -m 0644 "$source_dir/deploy/systemd/duty-bot.service" /etc/systemd/system/duty-bot.service
systemctl daemon-reload

if [ -s "$app/config.json" ] && [ -s "$app/.env" ]; then
    start_service
else
    printf '%s\n' "Prepare $app/config.json and $app/.env using the examples in $app." \
        'Then run: sudo sh install.sh start'
fi
