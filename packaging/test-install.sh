#!/bin/bash
# Installs, upgrades and removes Dashcam for real, from the .pkg and from the Homebrew formula. It
# changes system folders, so it runs only on CI's throwaway Macs.
#
# Usage: test-install.sh PKG SOURCE_ARCHIVE
set -euo pipefail

if [[ "${GITHUB_ACTIONS:-}" != true ]]; then
	echo "this installs system services: run it only in CI" >&2
	exit 1
fi
pkg=$1 archive=$2
plist=/Library/LaunchDaemons/com.github.iserganov.dashcamd.plist
store="/Library/Application Support/Dashcam"
installed=/Library/Dashcam/bin/dashcam

fail() {
	echo "FAILED: $*" >&2
	tail -n 40 /Library/Logs/Dashcam/dashcamd.log >&2 || true
	grep -i dashcam /var/log/install.log | tail -n 40 >&2 || true
	exit 1
}

# healthy fails unless doctor, run without root, finds nothing wrong but Full Disk Access: nobody is
# there to grant it.
healthy() {
	local report failed
	report=$("$1" doctor --output json) || true
	echo "$report"
	failed=$(jq -r '.checks[] | select(.verdict == "fail") | .name' <<<"$report")
	[[ -z "$failed" || "$failed" == "Full Disk Access" ]] || fail "doctor: $failed"
	jq -e '.checks[] | select(.name == "Service" and .verdict == "ok")' <<<"$report" >/dev/null || fail "no service"
	jq -e '.checks[] | select(.name == "Version" and .verdict == "ok")' <<<"$report" >/dev/null || fail "another version runs"
}

# gone fails unless uninstall left nothing but the store.
gone() {
	local path
	for path in /Library/Dashcam /Library/Logs/Dashcam "$plist" /etc/paths.d/dashcam /Applications/Dashcam.app; do
		[[ ! -e "$path" ]] || fail "$path is still there"
	done
	! pgrep -x dashcamd || fail "dashcamd still runs"
	sudo test -e "$store/index.db" || fail "the store is gone"
}

echo "== install the .pkg"
sudo installer -pkg "$pkg" -target /
healthy "$installed"
[[ -d /Applications/Dashcam.app ]] || fail "no app"

echo "== install it again, keeping dashcamd's flags"
sudo "$installed" install -- --retention-days 7
sudo installer -pkg "$pkg" -target /
healthy "$installed"
grep -q -- --retention-days "$plist" || fail "the flags are lost"

echo "== uninstall"
sudo "$installed" uninstall
gone

echo "== install the Homebrew formula"
export HOMEBREW_NO_AUTO_UPDATE=1 HOMEBREW_NO_INSTALL_CLEANUP=1
brew tap-new --no-git local/dashcam
make -s formula URL="file://$archive" SHA256="$(shasum -a 256 "$archive" | cut -d' ' -f1)" \
	>"$(brew --repository local/dashcam)/Formula/dashcam.rb"
brew install --build-from-source local/dashcam/dashcam
brew test local/dashcam/dashcam
sudo "$(brew --prefix)/bin/dashcam" install
healthy "$(brew --prefix)/bin/dashcam"
sudo "$(brew --prefix)/bin/dashcam" uninstall
gone
echo "all passed"
