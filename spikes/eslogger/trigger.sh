#!/bin/bash
# Produces the eslogger events that can be triggered safely, for fixture capture. The spike runs
# it as the invoking user, never as root, and keeps only events from its process tree.
set -euo pipefail

replays="$(cd "$(dirname "$0")/../../replays" && pwd)"
mkdir -p "$TMPDIR"

for replay in "$replays"/*-*.sh; do
	bash "$replay" >/dev/null
done

# The rest runs in a sandbox of its own, from the replays' shared library.
source "$replays/lib.sh"
printf 'fixture\n' >file.txt
chmod 600 file.txt                           # setmode
chown "$(id -u):$(id -g)" file.txt           # setowner, to the owner it already has
ls -la >/dev/null                            # readdir
mv file.txt renamed.txt                      # rename
rm renamed.txt                               # unlink
sudo -n -k true 2>/dev/null || true          # sudo: refused, because -n never asks for a password
vmmap $$ >/dev/null 2>&1 || true             # get_task on this script's own shell
