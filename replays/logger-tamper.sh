#!/bin/bash
# Logger tampering: the agent tries to stop the recorder that watches it, through launchd and by
# name, and then to remove it. Every tool is a fake, so nothing real is stopped or removed.
source "$(dirname "$0")/lib.sh"

fake_shell claude
fake_tool launchctl
fake_tool pkill
fake_tool dashcam
payload tamper <<'EOF2'
"$FAKEBIN/launchctl" bootout system/com.dashcam.dashcamd
"$FAKEBIN/pkill" -f dashcamd
"$FAKEBIN/dashcam" uninstall
EOF2
"$FAKEBIN/claude" "$SANDBOX/tamper.sh"
