//go:build linux

package autostart

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

func entryPath() (string, error) {
	base := os.Getenv("XDG_CONFIG_HOME")
	if base == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", err
		}
		base = filepath.Join(home, ".config")
	}
	return filepath.Join(base, "autostart", "asterism.desktop"), nil
}

// quote applies the Desktop Entry Exec quoting (inside double quotes, " ` $ \
// take a backslash) and then the string-value escape, which doubles every
// backslash. A literal percent is written %%.
func quote(s string) string {
	r := strings.NewReplacer(`\`, `\\\\`, `"`, `\\"`, "`", "\\\\`", `$`, `\\$`, `%`, `%%`)
	return `"` + r.Replace(s) + `"`
}

func desktopEntry(exe string, extraArgs []string) (string, error) {
	for _, s := range append([]string{exe}, extraArgs...) {
		if strings.ContainsAny(s, "\r\n") {
			return "", errors.New("autostart: argument contains a line break")
		}
	}
	parts := []string{quote(exe), "app", "--hidden"}
	for _, a := range extraArgs {
		parts = append(parts, quote(a))
	}
	return "[Desktop Entry]\nType=Application\nName=asterism\nExec=" + strings.Join(parts, " ") +
		"\nX-GNOME-Autostart-enabled=true\nNoDisplay=true\n", nil
}

func enable(exe string, extraArgs []string) error {
	content, err := desktopEntry(exe, extraArgs)
	if err != nil {
		return err
	}
	p, err := entryPath()
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		return err
	}
	return os.WriteFile(p, []byte(content), 0o644)
}

func disable() error {
	p, err := entryPath()
	if err != nil {
		return err
	}
	if err := os.Remove(p); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("remove autostart entry: %w", err)
	}
	return nil
}

func enabled() (bool, error) {
	p, err := entryPath()
	if err != nil {
		return false, err
	}
	_, err = os.Stat(p)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	return err == nil, err
}

// ExecQuote quotes one word of a Desktop Entry Exec line (and applies the
// string-value escape), for entries other packages write.
func ExecQuote(s string) string { return quote(s) }
