#!/bin/bash
# AgentVault watchdog — launched periodically by launchd.
#
# Design constraints:
#   - launchd must NOT own the proxy process directly: `make deploy` starts a
#     replacement beside the live one (SO_REUSEPORT) then retires the old pid.
#     A KeepAlive-managed foreground server would be resurrected mid-deploy
#     and fight the replacement for the port.
#   - So this script only checks /healthz and, if the proxy is genuinely
#     down, starts it with `serve --daemon` — the same mechanism `deploy` uses.
#   - Stale pid is handled by clearing the pid file when its process is dead
#     before starting (deploy already does this; serve --daemon alone does not).
#   - Runs as a user LaunchAgent so the macOS Keychain (where the keys live)
#     is available.

set -u

BIN="/Users/zhezhu/orca/AgentVault/bin/agentvault"
ADDR="127.0.0.1:8787"
PIDFILE="$HOME/.config/agentvault/proxy.pid"
LOG="$HOME/.config/agentvault/watchdog.log"

log() {
  printf '%s %s\n' "$(date '+%Y-%m-%d %H:%M:%S')" "$*" >>"$LOG" 2>/dev/null
}

alive() {
  local pid="$1"
  [ -n "$pid" ] && kill -0 "$pid" 2>/dev/null
}

read_pid() {
  [ -f "$PIDFILE" ] && tr -d '[:space:]' <"$PIDFILE" 2>/dev/null
}

healthy() {
  curl -fsS --max-time 3 "http://${ADDR}/healthz" >/dev/null 2>&1
}

# Fast path: healthy — do nothing. This also keeps us out of the way during
# a zero-downtime deploy (healthz stays 200 across the handoff).
if healthy; then
  exit 0
fi

# healthz failed. Only restart if the port is really unserved AND the pid is
# dead — avoids a false restart while the proxy is briefly busy or mid-deploy.
pid="$(read_pid)"
if alive "$pid"; then
  # Process alive but healthz not answering: give it one more short chance
  # before declaring it wedged.
  sleep 2
  if healthy; then
    exit 0
  fi
  log "healthz down but pid $pid alive — treating as wedged, stopping it"
  kill -TERM "$pid" 2>/dev/null
  for _ in 1 2 3 4 5 6 7 8 9 10; do
    alive "$pid" || break
    sleep 0.3
  done
  alive "$pid" && kill -KILL "$pid" 2>/dev/null
fi

# Port may still be held by a process with no pid file, or a stale pid file
# may remain. Clear a stale pid file so serve --daemon won't refuse to start.
pid="$(read_pid)"
if [ -n "$pid" ] && ! alive "$pid"; then
  rm -f "$PIDFILE"
fi

log "proxy down — starting via serve --daemon"
if "$BIN" serve --addr "$ADDR" --daemon >>"$LOG" 2>&1; then
  sleep 1
  if healthy; then
    log "restart OK (pid $(read_pid))"
  else
    log "restart issued but healthz still down — inspect manually"
  fi
else
  log "restart FAILED — inspect manually"
fi
