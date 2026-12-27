#!/bin/bash
# Measures the CPU time that the installed dashcamd, its eslogger and its nettop use while an agent
# works. See gate1/README.md. Run it with make gate1.cpu. It needs no root.
#
# Usage: cpu.sh [SECONDS]
set -euo pipefail
cd "$(dirname "$0")/.."

duration=${1:-600}

fail() {
	echo "gate1.cpu: $*" >&2
	exit 1
}

# cpu_times prints the PID, name and CPU seconds of dashcamd and its two children.
cpu_times() {
	ps -axo pid=,ppid=,time=,comm= | awk -v daemon="$daemon" '
		$1 == daemon || $2 == daemon && $4 ~ /\/(eslogger|nettop)$/ {
			n = split($3, t, ":")
			s = 0
			for (i = 1; i <= n; i++) s = s * 60 + t[i]
			sub(/.*\//, "", $4)
			print $1, $4, s
		}' | sort
}

status() {
	bin/dashcam status --output json
}

before=$(status) || fail "cannot read the installed recorder's status"
[[ $(jq -r .recording.state <<<"$before") == recording ]] || fail "the installed recorder is not recording"
daemon=$(jq -r .recording.dashcamd.pid <<<"$before")
cpu_before=$(cpu_times)
[[ $(wc -l <<<"$cpu_before") -eq 3 ]] || fail "dashcamd, eslogger and nettop are not all running"
start=$(date +%s)

echo "measuring for $duration s: keep an agent working"
sleep "$duration"

cpu_after=$(cpu_times)
elapsed=$(($(date +%s) - start))
after=$(status)
[[ $(cut -d' ' -f1,2 <<<"$cpu_before") == $(cut -d' ' -f1,2 <<<"$cpu_after") ]] ||
	fail "one of the programs restarted during the run: run it again"

echo
jq -rn --argjson before "$before" --argjson after "$after" --argjson elapsed "$elapsed" '
	def grown(f): ($after.recording.dashcamd | f) - ($before.recording.dashcamd | f);
	"events read     \(grown(.collector.events) / $elapsed | round) a second",
	"from agents     \(grown(.filter.kept) / $elapsed | round) a second",
	"dropped         \(grown(.collector.dropped))"'
echo
paste -d' ' <(cut -d' ' -f2,3 <<<"$cpu_before") <(cut -d' ' -f3 <<<"$cpu_after") |
	awk -v elapsed="$elapsed" -v cores="$(sysctl -n hw.ncpu)" '
		function row(name, used) {
			printf "%-10s %11.1f%% %12.2f%%\n", name, used / elapsed * 100, used / elapsed / cores * 100
		}
		BEGIN { printf "%-10s %12s %13s\n", "PROGRAM", "OF ONE CORE", "OF " cores " CORES" }
		{ row($1, $3 - $2); total += $3 - $2 }
		END {
			row("together", total)
			ok = total / elapsed / cores * 100 < 3
			printf "\n%s: the budget is under 3%% of the machine\n", ok ? "within budget" : "OVER BUDGET"
			exit !ok
		}'
