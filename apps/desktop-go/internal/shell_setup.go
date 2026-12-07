package internal

import (
	"os"
	"path/filepath"
	"strings"
)

const (
	blockStart = "# >>> airbridge >>>"
	blockEnd   = "# <<< airbridge <<<"
)

// EnsureShellIntegration installs bash and fish completion blocks (for `kite`
// and `send <TAB>` peer+file completion) into the user's shell rc files.
func EnsureShellIntegration() error {
	home, err := os.UserHomeDir()
	if err != nil {
		return err
	}

	activeShell := filepath.Base(os.Getenv("SHELL"))
	targets := []struct {
		name, path, block string
	}{
		{
			"bash",
			filepath.Join(home, ".bashrc"),
			blockStart + "\n" +
				`export PATH="$HOME/.local/bin:$PATH"` + "\n" +
				`if command -v kite >/dev/null 2>&1; then` + "\n" +
				`  source <(kite completion bash)` + "\n" +
				`  send() { kite send "$@"; }` + "\n" +
				`  _kite_send() {` + "\n" +
				`    COMP_WORDS=("kite" "send" "${COMP_WORDS[@]:1}")` + "\n" +
				`    COMP_CWORD=$((COMP_CWORD + 1))` + "\n" +
				`    __start_kite` + "\n" +
				`  }` + "\n" +
				`  complete -o default -F _kite_send send` + "\n" +
				`fi` + "\n" + blockEnd,
		},
		{
			"fish",
			filepath.Join(home, ".config", "fish", "config.fish"),
			blockStart + "\n" +
				`fish_add_path -g "$HOME/.local/bin"` + "\n" +
				`if type -q kite` + "\n" +
				`  kite completion fish | source` + "\n" +
				`  function send --wraps='kite send'` + "\n" +
				`    kite send $argv` + "\n" +
				`  end` + "\n" +
				`end` + "\n" + blockEnd,
		},
	}

	for _, t := range targets {
		raw, err := os.ReadFile(t.path)
		if err != nil && activeShell != t.name {
			continue
		}
		existing := string(raw)

		var next string
		if s, e := strings.Index(existing, blockStart), strings.Index(existing, blockEnd); s != -1 && e > s {
			next = existing[:s] + t.block + existing[e+len(blockEnd):]
		} else {
			trimmed := strings.TrimRight(existing, "\n")
			if trimmed == "" {
				next = t.block + "\n"
			} else {
				next = trimmed + "\n\n" + t.block + "\n"
			}
		}

		if next != existing {
			if err := os.MkdirAll(filepath.Dir(t.path), 0o755); err != nil {
				return err
			}
			if err := os.WriteFile(t.path, []byte(next), 0o644); err != nil {
				return err
			}
		}
	}
	return nil
}
