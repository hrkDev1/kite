#!/usr/bin/env bash
set -euo pipefail

# Installs the Kite desktop client (`apps/desktop-go`), sets up shell
# integration (`kite` & `send <TAB>`), and enables/starts the systemd user service.
# Network pairing is left to the user (`kite network` or `kite tailscale`).

REPO_ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
BIN_DIR="${HOME}/.local/bin"
UNIT_DIR="${HOME}/.config/systemd/user"
UNIT_NAME="airbridge-desktop.service"

command -v go >/dev/null 2>&1 || { echo "Error: Go is required." >&2; exit 1; }
command -v systemctl >/dev/null 2>&1 || { echo "Error: systemd (systemctl) is required." >&2; exit 1; }

mkdir -p "$BIN_DIR" "$UNIT_DIR"

if systemctl --user is-active --quiet "${UNIT_NAME}" 2>/dev/null; then
  echo "==> Stopping existing ${UNIT_NAME}"
  systemctl --user stop "${UNIT_NAME}"
fi
pkill -u "${USER}" -f "${BIN_DIR}/(kite|airbridge-desktop) daemon" 2>/dev/null || true

echo "==> Removing any previous kite installation in ${BIN_DIR}"
rm -f "${BIN_DIR}/kite" "${BIN_DIR}/airbridge-desktop" "${BIN_DIR}/kite.new"
rm -f "${XDG_RUNTIME_DIR:-/tmp}"/airbridge-desktop*.sock
rm -f "${HOME}/.local/share/kio/servicemenus"/airbridge-send*.desktop
rm -f "${HOME}/.local/share/remoteview"/kite-devices*.desktop

echo "==> Building kite into ${BIN_DIR}/kite"
(cd "${REPO_ROOT}/apps/desktop-go" && go build -o "${BIN_DIR}/kite.new" .)
mv -f "${BIN_DIR}/kite.new" "${BIN_DIR}/kite"
chmod +x "${BIN_DIR}/kite"
ln -sf "${BIN_DIR}/kite" "${BIN_DIR}/airbridge-desktop"

echo "==> Setting up shell integration"
update_rc() {
  local rc_file="$1"
  local block="$2"
  local start_marker="# >>> airbridge >>>"
  local end_marker="# <<< airbridge <<<"

  mkdir -p "$(dirname "$rc_file")"
  touch "$rc_file"

  python3 - "$rc_file" "$start_marker" "$end_marker" "$block" <<'PY'
import pathlib, re, sys
p = pathlib.Path(sys.argv[1])
start, end, block = sys.argv[2], sys.argv[3], sys.argv[4]
txt = p.read_text()
pattern = re.compile(re.escape(start) + r".*?" + re.escape(end), re.S)
if pattern.search(txt):
    new_txt = pattern.sub(block, txt, count=1)
else:
    trimmed = txt.rstrip("\n")
    new_txt = (trimmed + "\n\n" + block + "\n") if trimmed else (block + "\n")
if new_txt != txt:
    p.write_text(new_txt)
PY
}

if [[ -f "${HOME}/.bashrc" || "$(basename "${SHELL:-}")" == "bash" ]]; then
  BASH_BLOCK='# >>> airbridge >>>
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
# <<< airbridge <<<'
  update_rc "${HOME}/.bashrc" "$BASH_BLOCK"
fi

if [[ -f "${HOME}/.config/fish/config.fish" || "$(basename "${SHELL:-}")" == "fish" ]]; then
  FISH_BLOCK='# >>> airbridge >>>
fish_add_path -g "$HOME/.local/bin"
if type -q kite
  kite completion fish | source
  function send --wraps='\''kite send'\''
    kite send $argv
  end
end
# <<< airbridge <<<'
  update_rc "${HOME}/.config/fish/config.fish" "$FISH_BLOCK"
fi

echo "==> Installing and starting ${UNIT_NAME}"
cat > "${UNIT_DIR}/${UNIT_NAME}" <<EOF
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

systemctl --user daemon-reload
systemctl --user enable "${UNIT_NAME}"
systemctl --user restart "${UNIT_NAME}"

echo ""
echo "Kite desktop client installed!"
echo "  Binary  : ${BIN_DIR}/kite"
echo "  Service : systemctl --user status ${UNIT_NAME}"
echo "  Next    : Reload your shell and run 'kite network' or 'kite tailscale' to connect."
