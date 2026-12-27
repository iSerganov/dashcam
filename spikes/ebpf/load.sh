#!/bin/bash
# A repeatable load for spike-ebpf measure and overhead, with what an agent does when nobody waits
# for it: a build, git, searches, many small files and short connections. It needs go, git and
# curl, and stays on this machine. It works in a temporary folder and removes it.
set -euo pipefail

work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
export HOME=$work GOCACHE=$work/cache GOFLAGS=-mod=mod GOTOOLCHAIN=local GIT_CONFIG_GLOBAL=/dev/null
cd "$work"

git init -q repo
cd repo
git config user.name load
git config user.email load@example.invalid
for i in $(seq 1 500); do
	mkdir -p "src/$((i % 20))"
	echo "file $i" >"src/$((i % 20))/$i.txt"
done
git add .
git commit -q -m files
for i in $(seq 1 30); do
	echo "change $i" >>"src/1/1.txt"
	git status --short >/dev/null
	git commit -q -a -m "change $i"
	grep -r "file $i" src >/dev/null
	# Nothing listens there: the connection is refused, and still seen.
	curl -s "http://127.0.0.1:9/" >/dev/null || true
done
go build -o /dev/null net/http cmd/gofmt
