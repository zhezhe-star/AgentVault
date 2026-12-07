#!/bin/bash
# Install the DeepSeek fallback proxy as a user LaunchAgent.
#
# Deliberately separate from the main agent's lifecycle: this script only
# ever touches the label com.agentvault.fallback, the directory
# ~/.config/agentvault-fallback and port 8789. The main proxy (8787), its
# watchdog and `make deploy` are neither read nor written here.
set -euo pipefail

REPO="$(cd "$(dirname "$0")/.." && pwd)"
DEST="$HOME/.config/agentvault-fallback"
LABEL="com.agentvault.fallback"
PLIST_DST="$HOME/Library/LaunchAgents/${LABEL}.plist"

echo "==> building fallback proxy"
# fallback is its own Go module: build from inside its directory.
(cd "$REPO/fallback" && go build -o "$DEST/bin/agentvault-fallback" .)

mkdir -p "$DEST"
sed "s|/Users/zhezhu/|$HOME/|g" "$REPO/fallback/launchd/${LABEL}.plist" > "$PLIST_DST"

echo "==> loading $LABEL"
launchctl unload "$PLIST_DST" 2>/dev/null || true
launchctl load "$PLIST_DST"

sleep 1
if curl -fsS --max-time 3 http://127.0.0.1:8789/healthz >/dev/null; then
  echo "==> fallback proxy healthy on 127.0.0.1:8789"
else
  echo "==> WARNING: healthz not answering — check $DEST/stderr.log" >&2
  exit 1
fi
