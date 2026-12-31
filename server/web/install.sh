#!/bin/sh
# Vitals agent installer.
#
# Linux server (root + systemd):
#   curl -fsSL https://monitor.example.com/install.sh | sudo env \
#     VITALS_KEY='<enrollment key>' VITALS_NAME='my-vm' sh -s -- https://monitor.example.com
#
# Android / Termux (or any machine without root):
#   curl -fsSL https://monitor.example.com/install.sh | env \
#     VITALS_KEY='<enrollment key>' VITALS_NAME='my-phone' sh -s -- https://monitor.example.com
set -eu

HUB_URL="${1:-${VITALS_URL:-}}"
KEY="${VITALS_KEY:-}"
NAME="${VITALS_NAME:-$(hostname 2>/dev/null || uname -n)}"

say() { printf '%s\n' "$*"; }
fail() { printf 'vitals installer: %s\n' "$*" >&2; exit 1; }

[ -n "$HUB_URL" ] || fail "hub URL is required: pass it after 'sh -s --', e.g. sh -s -- https://monitor.example.com"
[ -n "$KEY" ] || fail "VITALS_KEY is required (the AGENT_KEY from your hub's environment)"
case "$HUB_URL" in
  http://*|https://*) ;;
  *) fail "hub URL must start with http:// or https://" ;;
esac
HUB_URL="${HUB_URL%/}"
case "$NAME" in
  *"
"*) fail "VITALS_NAME must be a single line" ;;
esac

command -v curl >/dev/null 2>&1 || command -v wget >/dev/null 2>&1 || fail "curl or wget is required"

OS_NAME="$(uname -s)"
[ "$OS_NAME" = "Linux" ] || fail "this installer supports Linux and Termux only; detected $OS_NAME"

case "$(uname -m)" in
  x86_64|amd64) ARCH=amd64 ;;
  aarch64|arm64) ARCH=arm64 ;;
  armv7l|armv7|armv8l) ARCH=armv7 ;;
  *) fail "unsupported architecture $(uname -m); prebuilt agents exist for x86_64, aarch64 and armv7l" ;;
esac

BIN_NAME="vitals-agent-linux-$ARCH"
DOWNLOAD_URL="$HUB_URL/agent/$BIN_NAME"

TMP_DIR="$(mktemp -d "${TMPDIR:-/tmp}/vitals-install.XXXXXX")"
cleanup() { rm -rf "$TMP_DIR"; }
trap cleanup EXIT HUP INT TERM

download() {
  if command -v curl >/dev/null 2>&1; then
    curl -fsSL --connect-timeout 15 --max-time 120 -o "$TMP_DIR/vitals-agent" "$DOWNLOAD_URL"
  else
    wget -q -T 20 -O "$TMP_DIR/vitals-agent" "$DOWNLOAD_URL"
  fi
}

say "Downloading $BIN_NAME ..."
download || fail "could not download $DOWNLOAD_URL"
[ -s "$TMP_DIR/vitals-agent" ] || fail "downloaded agent binary is empty"
chmod 0755 "$TMP_DIR/vitals-agent"
"$TMP_DIR/vitals-agent" --version >/dev/null 2>&1 || fail "the downloaded agent cannot run on this machine"

IS_ROOT=0
[ "$(id -u)" = "0" ] && IS_ROOT=1
HAS_SYSTEMD=0
if [ -d /run/systemd/system ] && command -v systemctl >/dev/null 2>&1; then
  HAS_SYSTEMD=1
fi

# ---------------------------------------------------------------------------
# System-wide install: root + systemd (normal Linux servers)
# ---------------------------------------------------------------------------
if [ "$IS_ROOT" = "1" ] && [ "$HAS_SYSTEMD" = "1" ] && [ "${VITALS_USER_INSTALL:-0}" != "1" ]; then
  BIN_PATH=/usr/local/bin/vitals-agent
  CONF_DIR=/etc/vitals
  CONF_PATH="$CONF_DIR/agent.conf"
  STATE_DIR=/var/lib/vitals
  STATE_PATH="$STATE_DIR/agent.json"
  UNIT_PATH=/etc/systemd/system/vitals-agent.service

  mkdir -p /usr/local/bin "$CONF_DIR" "$STATE_DIR"
  chmod 0755 /usr/local/bin
  chmod 0700 "$CONF_DIR" "$STATE_DIR"
  install -m 0755 "$TMP_DIR/vitals-agent" "$BIN_PATH" 2>/dev/null || { cp "$TMP_DIR/vitals-agent" "$BIN_PATH" && chmod 0755 "$BIN_PATH"; }

  ( umask 077; printf 'VITALS_URL=%s\nVITALS_KEY=%s\nVITALS_NAME=%s\nVITALS_STATE=%s\n' \
      "$HUB_URL" "$KEY" "$NAME" "$STATE_PATH" > "$CONF_PATH" )
  chmod 0600 "$CONF_PATH"

  cat > "$UNIT_PATH" <<'UNIT'
[Unit]
Description=Vitals machine agent
After=network-online.target
Wants=network-online.target

[Service]
Type=simple
ExecStart=/usr/local/bin/vitals-agent --config /etc/vitals/agent.conf
Restart=always
RestartSec=10
StateDirectory=vitals
StateDirectoryMode=0700
ProtectSystem=strict
ProtectHome=true
PrivateTmp=true
NoNewPrivileges=true
RestrictSUIDSGID=true

[Install]
WantedBy=multi-user.target
UNIT

  systemctl daemon-reload
  systemctl enable vitals-agent >/dev/null 2>&1 || true
  systemctl restart vitals-agent

  sleep 1
  if systemctl is-active --quiet vitals-agent; then
    say ""
    say "vitals-agent is installed and running as a systemd service."
    say "  machine name : $NAME"
    say "  hub          : $HUB_URL"
    say "  config       : $CONF_PATH (root only)"
    say ""
    say "It should appear on your dashboard within a few seconds."
    say "Logs: journalctl -u vitals-agent -f"
  else
    say ""
    say "vitals-agent was installed, but the service is not running yet."
    say "Check the logs with: journalctl -u vitals-agent -n 50 --no-pager"
    say "Common cause: a wrong or rotated VITALS_KEY, or a duplicate name with a deleted token."
    exit 1
  fi
  exit 0
fi

# ---------------------------------------------------------------------------
# Per-user install: Termux and machines without root / systemd
# ---------------------------------------------------------------------------
BIN_DIR="$HOME/.local/bin"
CONF_DIR="${XDG_CONFIG_HOME:-$HOME/.config}/vitals"
STATE_DIR="${XDG_STATE_HOME:-$HOME/.local/state}/vitals"
BIN_PATH="$BIN_DIR/vitals-agent"
CONF_PATH="$CONF_DIR/agent.conf"
STATE_PATH="$STATE_DIR/agent.json"

mkdir -p "$BIN_DIR" "$CONF_DIR" "$STATE_DIR"
chmod 0700 "$CONF_DIR" "$STATE_DIR"
cp "$TMP_DIR/vitals-agent" "$BIN_PATH"
chmod 0755 "$BIN_PATH"
( umask 077; printf 'VITALS_URL=%s\nVITALS_KEY=%s\nVITALS_NAME=%s\nVITALS_STATE=%s\n' \
    "$HUB_URL" "$KEY" "$NAME" "$STATE_PATH" > "$CONF_PATH" )
chmod 0600 "$CONF_PATH"

say ""
say "vitals-agent is installed for $(id -un 2>/dev/null || echo this user)."
say "  machine name : $NAME"
say "  hub          : $HUB_URL"
say "  binary       : $BIN_PATH"
say "  config       : $CONF_PATH (mode 600)"
say ""
say "Start it in the foreground:"
say "  \"$BIN_PATH\" --config \"$CONF_PATH\""
say ""
say "To keep it running in the background:"
if [ -n "${TERMUX_VERSION:-}" ] || [ -n "${PREFIX:-}" ]; then
  say "  This looks like Termux. Install termux-services (pkg install termux-services),"
  say "  then create \$PREFIX/var/service/vitals/run containing:"
  say "    #!/data/data/com.termux/files/usr/bin/sh"
  say "    exec $BIN_PATH --config $CONF_PATH"
  say "  make it executable and run: sv-enable vitals && sv up vitals"
  say "  Disable Termux battery optimisation for reliable 24/7 reporting."
else
  say "  nohup \"$BIN_PATH\" --config \"$CONF_PATH\" >/dev/null 2>&1 &"
  say "  (or add that command to your init system of choice)"
fi
