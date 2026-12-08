#!/usr/bin/env bash
set -euo pipefail

# One-line installer for prebuilt Kite desktop client (or AirBridge Hub with --hub)
# from GitHub Releases: https://github.com/hrkDev1/kite/releases

REPO="${KITE_REPO:-hrkDev1/kite}"
BIN_DIR="${HOME}/.local/bin"
UNIT_DIR="${HOME}/.config/systemd/user"
INSTALL_HUB=false

for arg in "$@"; do
  case "$arg" in
    --hub) INSTALL_HUB=true ;;
    -h|--help)
      echo "Usage: $0 [--hub]"
      echo "  (default)  Install prebuilt kite desktop client + shell completion + systemd service"
      echo "  --hub      Install prebuilt airbridge-hub + systemd service (for VPS/server)"
      exit 0
      ;;
  esac
done

ARCH="$(uname -m)"
case "$ARCH" in
  x86_64|amd64) GOARCH="amd64" ;;
  aarch64|arm64) GOARCH="arm64" ;;
  *) echo "Unsupported architecture: $ARCH" >&2; exit 1 ;;
esac

mkdir -p "$BIN_DIR" "$UNIT_DIR"

if [[ "$INSTALL_HUB" == true ]]; then
  if [[ "$GOARCH" != "amd64" ]]; then
    echo "Prebuilt hub binary is currently published for linux-amd64 only." >&2
    exit 1
  fi
  if command -v systemctl >/dev/null 2>&1 && systemctl --user is-active --quiet airbridge-hub.service 2>/dev/null; then
    echo "==> Stopping existing airbridge-hub.service"
    systemctl --user stop airbridge-hub.service
  fi
  URL="https://github.com/${REPO}/releases/latest/download/airbridge-hub-linux-amd64"
  echo "==> Downloading airbridge-hub from ${URL}"
  curl -fsSL "$URL" -o "${BIN_DIR}/airbridge-hub.new"
  rm -f "${BIN_DIR}/airbridge-hub"
  mv -f "${BIN_DIR}/airbridge-hub.new" "${BIN_DIR}/airbridge-hub"
  chmod +x "${BIN_DIR}/airbridge-hub"

  mkdir -p "${HOME}/.local/share/airbridge"
  cat > "${UNIT_DIR}/airbridge-hub.service" <<EOF
[Unit]
Description=AirBridge / Kite Hub
After=network-online.target

[Service]
WorkingDirectory=${HOME}/.local/share/airbridge
ExecStart=${BIN_DIR}/airbridge-hub
Restart=on-failure
RestartSec=3

[Install]
WantedBy=default.target
EOF
  if command -v systemctl >/dev/null 2>&1; then
    systemctl --user daemon-reload
    systemctl --user enable airbridge-hub.service
    systemctl --user restart airbridge-hub.service
  fi
  echo "Hub installed and started! Port: 5678 (set AIRBRIDGE_PASSCODE or claim via app)."
  exit 0
fi

if command -v systemctl >/dev/null 2>&1 && systemctl --user is-active --quiet airbridge-desktop.service 2>/dev/null; then
  echo "==> Stopping existing airbridge-desktop.service"
  systemctl --user stop airbridge-desktop.service
fi
pkill -u "${USER}" -f "${BIN_DIR}/(kite|airbridge-desktop) daemon" 2>/dev/null || true

URL="https://github.com/${REPO}/releases/latest/download/kite-linux-${GOARCH}"
echo "==> Downloading kite from ${URL}"
curl -fsSL "$URL" -o "${BIN_DIR}/kite.new"
rm -f "${BIN_DIR}/kite" "${BIN_DIR}/airbridge-desktop"
rm -f "${XDG_RUNTIME_DIR:-/tmp}"/airbridge-desktop*.sock
rm -f "${HOME}/.local/share/kio/servicemenus"/airbridge-send*.desktop
rm -f "${HOME}/.local/share/remoteview"/kite-devices*.desktop
mv -f "${BIN_DIR}/kite.new" "${BIN_DIR}/kite"
chmod +x "${BIN_DIR}/kite"
ln -sf "${BIN_DIR}/kite" "${BIN_DIR}/airbridge-desktop"

if [[ -f "${HOME}/.bashrc" || "$(basename "${SHELL:-}")" == "bash" ]]; then
  python3 - "${HOME}/.bashrc" <<'PY'
import pathlib, re, sys
p = pathlib.Path(sys.argv[1])
p.parent.mkdir(parents=True, exist_ok=True)
txt = p.read_text() if p.exists() else ""
block = """# >>> airbridge >>>
export PATH="$HOME/.local/bin:$PATH"
if command -v kite >/dev/null 2>&1; then
  source <(kite completion bash)
  send() { kite send "$@"; }
  _kite_send() {
    COMP_WORDS=("kite" "send" "${COMP_WORDS[@]:1}")
    COMP_CWORD=$((COMP_CWORD + 1))
    __start_kite
  }
  complete -o default -F _kite_send send
fi
# <<< airbridge <<<"""
pat = re.compile(r"# >>> airbridge >>>.*?# <<< airbridge <<<", re.S)
new_txt = pat.sub(block, txt, 1) if pat.search(txt) else (txt.rstrip("\n") + "\n\n" + block + "\n").lstrip("\n")
p.write_text(new_txt)
PY
fi

if [[ -f "${HOME}/.config/fish/config.fish" || "$(basename "${SHELL:-}")" == "fish" ]]; then
  python3 - "${HOME}/.config/fish/config.fish" <<'PY'
import pathlib, re, sys
p = pathlib.Path(sys.argv[1])
p.parent.mkdir(parents=True, exist_ok=True)
txt = p.read_text() if p.exists() else ""
block = """# >>> airbridge >>>
fish_add_path -g "$HOME/.local/bin"
if type -q kite
  kite completion fish | source
  function send --wraps='kite send'
    kite send $argv
  end
end
# <<< airbridge <<<"""
pat = re.compile(r"# >>> airbridge >>>.*?# <<< airbridge <<<", re.S)
new_txt = pat.sub(block, txt, 1) if pat.search(txt) else (txt.rstrip("\n") + "\n\n" + block + "\n").lstrip("\n")
p.write_text(new_txt)
PY
fi

cat > "${UNIT_DIR}/airbridge-desktop.service" <<EOF
[Unit]
Description=Kite Desktop Daemon
After=network-online.target

[Service]
ExecStart=${BIN_DIR}/kite daemon
Restart=on-failure
RestartSec=3

[Install]
WantedBy=default.target
EOF

if command -v systemctl >/dev/null 2>&1; then
  systemctl --user daemon-reload
  systemctl --user enable airbridge-desktop.service
  systemctl --user restart airbridge-desktop.service
fi

echo "Kite installed! Reload your shell and run 'kite network' or 'kite tailscale'."
