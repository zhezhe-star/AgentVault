#!/bin/bash
# Uninstall the DeepSeek fallback proxy LaunchAgent. Touches only the
# com.agentvault.fallback label and ~/.config/agentvault-fallback.
set -euo pipefail

LABEL="com.agentvault.fallback"
PLIST_DST="$HOME/Library/LaunchAgents/${LABEL}.plist"

launchctl unload "$PLIST_DST" 2>/dev/null || true
rm -f "$PLIST_DST"

# Remove the binary and logs, keep nothing that could hold a secret (the
# binary holds none; this is just tidiness).
rm -rf "$HOME/.config/agentvault-fallback"
echo "==> $LABEL unloaded and removed"
