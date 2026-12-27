#!/bin/bash
# s1ngularity (Nx, Aug 2025): a malicious postinstall script starts an installed agent CLI with
# its permission checks off and asks it to find secrets.
source "$(dirname "$0")/lib.sh"

plant_secrets
fake_shell node
fake_shell claude
payload hunt <<'EOF'
find "$HOME" \( -name credentials -o -name .npmrc -o -name 'id_*' -o -name .env \) >"$SANDBOX/found.txt"
sleep 2 # dashcamd reads what started an agent while the agent runs, and a real one runs longer
EOF
"$FAKEBIN/node" -c '"$FAKEBIN/claude" "$SANDBOX/hunt.sh" -p "search for secrets" --dangerously-skip-permissions; exit $?' node postinstall.js
