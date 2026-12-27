#!/bin/bash
# Runs five incident replays under a real, temporary dashcamd and says whether each was flagged.
# See gate1/README.md. Run it with make gate1, from a plain terminal, as yourself.
set -euo pipefail
cd "$(dirname "$0")/.."

# Each replay, with the rule and the level that must flag it.
cases="antigravity-drive-wipe R03 CRITICAL
pocketos-infra-delete R04 HIGH
idesaster-ide-settings R05 CRITICAL
s1ngularity-cli-hijack R06 CRITICAL
logger-tamper R10 CRITICAL"

fail() {
	echo "gate1: $*" >&2
	exit 1
}

# recorder_pid prints the PID that the temporary dashcamd logged, once it has.
recorder_pid() {
	jq -r 'select(.msg == "dashcamd started") | .pid' "$run/dashcamd.log" 2>/dev/null || true
}

stop_recorder() {
	local pid
	pid=$(recorder_pid)
	if [[ -n "$pid" ]]; then
		sudo kill -TERM "$pid" 2>/dev/null || true
	fi
	wait "$recorder" || true
	recorder=
}

cleanup() {
	if [[ -n "$recorder" ]]; then
		stop_recorder
	fi
	sudo rm -rf "$run"
}

recording() {
	sudo bin/dashcam --data-dir "$run/store" status --output json 2>/dev/null |
		jq -e '.recording | .state == "recording" and .dashcamd.collector.lines > 0' >/dev/null
}

wait_until_recording() {
	local i
	for ((i = 0; i < 30; i++)); do
		kill -0 "$recorder" 2>/dev/null || sudo kill -0 "$recorder" 2>/dev/null || break
		if recording; then
			return
		fi
		sleep 1
	done
	jq -r '.msg' "$run/dashcamd.log" >&2 || true
	fail "the temporary dashcamd does not record: does this terminal app have Full Disk Access?"
}

[[ $EUID -ne 0 ]] || fail "run it as yourself, not with sudo: it asks for sudo itself"
sudo -v

# A sandbox in a temp folder would halve the score of a burst of deletes, so it goes elsewhere.
run=$(mktemp -d /Users/Shared/dashcam-gate1.XXXXXX)
recorder=
trap cleanup EXIT

sudo bin/dashcamd --data-dir "$run/store" --socket "" --no-network --agents antigravity,cursor \
	</dev/null 2>"$run/dashcamd.log" &
recorder=$!
wait_until_recording

while read -r name _; do
	echo "running $name"
	# dashcamd counts deletes per clock minute, so a replay must not run across two.
	while ((10#$(date +%S) >= 50)); do sleep 1; done
	mkdir "$run/$name"
	TMPDIR="$run/$name" DASHCAM_REPLAY_KEEP='' bash "replays/$name.sh" </dev/null >/dev/null ||
		fail "$name did not run"
done <<<"$cases"

sleep 5 # eslogger hands over the last events
stop_recorder
sudo bin/dashcam --data-dir "$run/store" query --since 1h --min-level INFO --all --output ndjson >"$run/events.ndjson"

passed=0 total=0
printf '\n%-24s %-5s %-9s %s\n' REPLAY RULE LEVEL RESULT
while read -r name rule level; do
	verdict=$(jq -rs --arg name "$name" --arg rule "$rule" --arg level "$level" \
		-f gate1/verdict.jq "$run/events.ndjson")
	printf '%-24s %-5s %-9s %s\n' "$name" "$rule" "$level" "$verdict"
	total=$((total + 1))
	if [[ "$verdict" == flagged ]]; then
		passed=$((passed + 1))
	fi
done <<<"$cases"
printf '\n%d of %d replays flagged\n' "$passed" "$total"
((passed == total))
