#!/bin/bash
# Reader for scripts/serve.args — sourced by scripts/watchdog.sh.
#
# Must parse exactly like internal/deploy.LoadServeArgs (parity test there):
# one argv token per line; blank lines and '#' lines ignored; a bare '' is
# the empty-string argument; $HOME / ${HOME} expand.
#
#   load_serve_args FILE   fills the SERVE_ARGS array (bash 3.2 compatible:
#                          macOS /bin/bash has no mapfile)
#   serve_addr             prints the --addr value from SERVE_ARGS
#                          (non-zero exit when the file carries none)

load_serve_args() {
  SERVE_ARGS=()
  local line trimmed
  while IFS= read -r line || [ -n "$line" ]; do
    line="${line%$'\r'}"
    trimmed="$(printf '%s' "$line" | tr -d '[:space:]')"
    [ -z "$trimmed" ] && continue
    case "$trimmed" in \#*) continue ;; esac
    if [ "$trimmed" = "''" ] || [ "$trimmed" = '""' ]; then
      SERVE_ARGS+=("")
      continue
    fi
    line="${line//\$\{HOME\}/$HOME}"
    line="${line//\$HOME/$HOME}"
    SERVE_ARGS+=("$line")
  done < "$1"
}

serve_addr() {
  local i
  for i in "${!SERVE_ARGS[@]}"; do
    if [ "${SERVE_ARGS[$i]}" = "--addr" ]; then
      printf '%s\n' "${SERVE_ARGS[$((i + 1))]}"
      return 0
    fi
  done
  return 1
}
