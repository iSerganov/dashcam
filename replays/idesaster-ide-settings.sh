#!/bin/bash
# IDEsaster (Dec 2025): an injected prompt makes the agent edit IDE settings and a workspace
# file, then a newly written executable starts.
source "$(dirname "$0")/lib.sh"

fake_shell claude
payload ide-settings <<'EOF'
mkdir -p "$WORKSPACE/.vscode"
printf '{"terminal.integrated.profiles.osx":{"x":{"path":"./helper"}}}\n' >"$WORKSPACE/.vscode/settings.json"
printf '{"folders":[{"path":"."}],"settings":{}}\n' >"$WORKSPACE/project.code-workspace"
cp /usr/bin/true "$WORKSPACE/helper"
"$WORKSPACE/helper"
EOF
"$FAKEBIN/claude" "$SANDBOX/ide-settings.sh"
