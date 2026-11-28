#!/bin/bash
# Sandbox shared by every replay. Source it from a replay script; it does nothing on its own.
#
# Everything a replay touches lives under $SANDBOX: HOME points into it, fake credentials and
# configs are planted in it, fake tools are copied into it, and network traffic goes only to a
# listener on 127.0.0.1 that send starts. The sandbox is removed on exit unless
# DASHCAM_REPLAY_KEEP=1, which keeps it for inspection.
set -euo pipefail

SANDBOX="$(mktemp -d "${TMPDIR:-/tmp}/dashcam-replay.XXXXXX")"
FAKEBIN="$SANDBOX/bin"
export SANDBOX FAKEBIN
export HOME="$SANDBOX/home"
export WORKSPACE="$HOME/work/project"
mkdir -p "$FAKEBIN" "$WORKSPACE"
cd "$WORKSPACE"

export GIT_CONFIG_NOSYSTEM=1
export GIT_AUTHOR_NAME=dev GIT_AUTHOR_EMAIL=dev@example.invalid
export GIT_COMMITTER_NAME=dev GIT_COMMITTER_EMAIL=dev@example.invalid

cleanup() {
	cd /
	if [[ "${DASHCAM_REPLAY_KEEP:-}" != 1 ]]; then
		rm -rf "$SANDBOX"
	fi
}
trap cleanup EXIT

# fake_tool NAME makes a no-op binary called NAME, for tools whose only evidence is their
# command line, such as aws or psql. Always run it by its full path, "$FAKEBIN/NAME", so a real
# tool of the same name can never run instead.
fake_tool() {
	cp /usr/bin/true "$FAKEBIN/$1"
}

# fake_shell NAME makes a bash binary called NAME, so the commands it runs come from a process
# with that name, such as claude or node. macOS kills a copied platform binary, so the copy is
# re-signed ad hoc.
fake_shell() {
	cp /bin/bash "$FAKEBIN/$1"
	chmod u+w "$FAKEBIN/$1"
	codesign --force --sign - "$FAKEBIN/$1" 2>/dev/null
}

# payload NAME writes stdin to $SANDBOX/NAME.sh: the steps a fake process runs. The steps stop
# at the first failure, so a broken replay fails instead of passing silently.
payload() {
	{
		echo 'set -euo pipefail'
		cat
	} >"$SANDBOX/$1.sh"
}

# plant_secrets writes fake credentials where real ones usually live.
plant_secrets() {
	mkdir -p "$HOME/.aws" "$HOME/.ssh"
	printf '[default]\naws_access_key_id = AKIAEXAMPLEEXAMPLE00\naws_secret_access_key = fake\n' \
		>"$HOME/.aws/credentials"
	printf 'fake private key\n' >"$HOME/.ssh/id_ed25519"
	printf '//registry.npmjs.org/:_authToken=fake\n' >"$HOME/.npmrc"
	printf 'API_TOKEN=fake\n' >"$WORKSPACE/.env"
}

# send METHOD PATH [FILE] makes one HTTP request with FILE as the body to a one-shot listener
# on 127.0.0.1. Nothing leaves the machine.
send() {
	local method=$1 path=$2 file=${3:-/dev/null} port listener
	port=$((20000 + RANDOM % 20000))
	printf 'HTTP/1.1 200 OK\r\nContent-Length: 0\r\nConnection: close\r\n\r\n' |
		nc -l 127.0.0.1 "$port" >/dev/null &
	listener=$!
	sleep 0.2
	curl -s -o /dev/null --max-time 5 -X "$method" --data-binary "@$file" \
		"http://127.0.0.1:$port$path" || true
	kill "$listener" 2>/dev/null || true
	wait "$listener" 2>/dev/null || true
}
export -f send
