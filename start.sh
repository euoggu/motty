#!/usr/bin/env bash
# Launch custom Motty (with macOS local tmux session wrapping).
set -euo pipefail

ROOT_DIR="$(cd "$(dirname "$0")" && pwd)"
cd "$ROOT_DIR"

VIVA_DIR="$(cd "$ROOT_DIR/.." && pwd)/viva"
CACHE_DIR="${MOTTY_CACHE_DIR:-$HOME/.cache/motty-custom}"
LOG_FILE="${MOTTY_LOG_FILE:-/tmp/motty-custom.log}"

MODE="release"   # release | dev | package
FOREGROUND=0
NO_BUILD=0
SYNC_VIVA=0

usage() {
	cat <<'EOF'
Usage: ./start.sh [options]

Build and launch custom Motty on macOS.

Options:
  --dev         Launch isolated Motty Dev (-tags dev, separate motty-dev data dir)
  --fg          Run in foreground instead of detaching to background
  --no-build    Skip `go build` and run the last cached binary directly
  --sync-viva   Clone/fetch ../viva and checkout the exact VIVA_REF from .github/workflows/tests.yml
  --package     Build a macOS Motty.app bundle using ../viva
  -h, --help    Show this help message

Environment:
  MOTTY_CACHE_DIR  Binary cache directory (default: ~/.cache/motty-custom)
  MOTTY_LOG_FILE   Background log file (default: /tmp/motty-custom.log)
  MOTTY_DATA_DIR   Override Motty data directory
EOF
}

while [ $# -gt 0 ]; do
	case "$1" in
	--dev)
		MODE="dev"
		;;
	--fg)
		FOREGROUND=1
		;;
	--no-build)
		NO_BUILD=1
		;;
	--sync-viva)
		SYNC_VIVA=1
		;;
	--package)
		MODE="package"
		;;
	-h|--help)
		usage
		exit 0
		;;
	*)
		printf 'Unknown option: %s\n\n' "$1" >&2
		usage >&2
		exit 2
		;;
	esac
	shift
done

say() {
	printf '==> %s\n' "$*"
}

resolve_viva_ref() {
	sed -n 's/^[[:space:]]*VIVA_REF:[[:space:]]*//p' "$ROOT_DIR/.github/workflows/tests.yml" | head -n 1 | tr -d '[:space:]'
}

ensure_viva() {
	local ref
	ref="$(resolve_viva_ref)"
	if [ ! -d "$VIVA_DIR/.git" ]; then
		if [ "$SYNC_VIVA" -eq 1 ]; then
			say "Cloning sibling viva repository into $VIVA_DIR"
			git clone https://github.com/vivaui/viva "$VIVA_DIR"
		else
			printf 'Error: sibling viva checkout not found at %s\n' "$VIVA_DIR" >&2
			printf 'Run `./start.sh --sync-viva` to clone and pin it automatically.\n' >&2
			exit 1
		fi
	fi
	if [ "$SYNC_VIVA" -eq 1 ]; then
		say "Fetching viva updates"
		git -C "$VIVA_DIR" fetch origin
		if [ -n "$ref" ]; then
			say "Checking out pinned VIVA_REF=$ref"
			git -C "$VIVA_DIR" checkout "$ref"
		fi
	fi
}

check_tmux_hint() {
	if command -v tmux >/dev/null 2>&1 || [ -x /opt/homebrew/bin/tmux ] || [ -x /usr/local/bin/tmux ]; then
		return 0
	fi
	printf 'Note: tmux was not detected in PATH or Homebrew; install via `brew install tmux` to use local tmux wrapping.\n' >&2
}

ensure_viva
check_tmux_hint

if [ "$MODE" = "package" ]; then
	say "Packaging macOS Motty.app via $VIVA_DIR"
	exec go -C "$VIVA_DIR" run ./cmd/viva package -C "$ROOT_DIR" --format app
fi

if [ "$MODE" = "dev" ]; then
	if [ "$FOREGROUND" -eq 1 ]; then
		say "Launching Motty Dev in foreground (tools/dev.sh --once)"
		exec bash "$ROOT_DIR/tools/dev.sh" --once
	fi
	say "Building and launching Motty Dev in background (log: /tmp/motty-dev.log)"
	nohup bash "$ROOT_DIR/tools/dev.sh" --once >/tmp/motty-dev-launcher.log 2>&1 </dev/null &
	LAUNCHER_PID=$!
	# Wait briefly to report whether Motty Dev came up cleanly.
	for _ in $(seq 1 40); do
		if grep -q "motty: started" /tmp/motty-dev.log 2>/dev/null; then
			say "Motty Dev started (see /tmp/motty-dev.log)"
			exit 0
		fi
		if ! kill -0 "$LAUNCHER_PID" 2>/dev/null; then
			cat /tmp/motty-dev-launcher.log >&2 || true
			exit 1
		fi
		sleep 0.5
	done
	say "Motty Dev is still building/starting in background (launcher pid $LAUNCHER_PID, log: /tmp/motty-dev-launcher.log)"
	exit 0
fi

mkdir -p "$CACHE_DIR"
BIN="$CACHE_DIR/motty"

if [ "$NO_BUILD" -eq 0 ] || [ ! -x "$BIN" ]; then
	say "Building Motty -> $BIN"
	go build -o "$BIN" ./cmd/motty
	# Sign with Motty's persistent local macOS development certificate when
	# available so macOS Keychain access stays stable across rebuilds.
	if [ "$(uname -s)" = "Darwin" ] && [ -f "$ROOT_DIR/tools/macos_dev_signing.sh" ]; then
		# shellcheck disable=SC1091
		. "$ROOT_DIR/tools/macos_dev_signing.sh"
		if macos_dev_signing_sign "$BIN" "${MOTTY_DEV_SIGN_IDENTITY:-}"; then
			say "Signed binary with local macOS development identity"
		else
			printf 'Warning: development signing skipped; continuing with ad-hoc binary.\n' >&2
		fi
	fi
fi

if [ "$FOREGROUND" -eq 1 ]; then
	say "Running $BIN in foreground"
	exec "$BIN"
fi

: >"$LOG_FILE"
nohup "$BIN" >>"$LOG_FILE" 2>&1 </dev/null &
PID=$!
for _ in $(seq 1 30); do
	if grep -q "motty: started" "$LOG_FILE" 2>/dev/null; then
		say "Motty started (pid $PID, log: $LOG_FILE)"
		exit 0
	fi
	if grep -q "motty: secondary launch handed off" "$LOG_FILE" 2>/dev/null; then
		say "Motty is already running; brought existing window to front"
		exit 0
	fi
	if ! kill -0 "$PID" 2>/dev/null; then
		printf 'Motty exited unexpectedly. Log:\n' >&2
		cat "$LOG_FILE" >&2 || true
		exit 1
	fi
	sleep 0.2
done

say "Motty launched (pid $PID, log: $LOG_FILE)"
