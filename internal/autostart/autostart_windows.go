//go:build windows

package autostart

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
)

func lnkPath() (string, error) {
	appData := os.Getenv("APPDATA")
	if appData == "" {
		return "", errors.New("autostart: APPDATA is not set")
	}
	return filepath.Join(appData, "Microsoft", "Windows", "Start Menu", "Programs", "Startup", "asterism.lnk"), nil
}

// quoteArg quotes one argument for the Windows command line (CommandLineToArgvW rules).
func quoteArg(s string) string {
	return syscall.EscapeArg(s)
}

// Values travel in the child's environment, never interpolated in the script.
const script = "$s=(New-Object -ComObject WScript.Shell).CreateShortcut($env:AST_LNK);$s.TargetPath=$env:AST_EXE;$s.Arguments=$env:AST_ARGS;$s.Save()"

// CreateShortcut writes a .lnk to exe with the given arguments (quoted here).
func CreateShortcut(lnk, exe string, args []string) error {
	if err := os.MkdirAll(filepath.Dir(lnk), 0o755); err != nil {
		return err
	}
	q := make([]string, len(args))
	for i, a := range args {
		q[i] = quoteArg(a)
	}
	cmd := exec.Command("powershell", "-NoProfile", "-NonInteractive", "-Command", script)
	cmd.Env = append(os.Environ(), "AST_LNK="+lnk, "AST_EXE="+exe, "AST_ARGS="+strings.Join(q, " "))
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("create shortcut: %w: %s", err, strings.TrimSpace(string(out)))
	}
	return nil
}

func enable(exe string, extraArgs []string) error {
	p, err := lnkPath()
	if err != nil {
		return err
	}
	return CreateShortcut(p, exe, append([]string{"app", "--hidden"}, extraArgs...))
}

func disable() error {
	p, err := lnkPath()
	if err != nil {
		return err
	}
	if err := os.Remove(p); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

func enabled() (bool, error) {
	p, err := lnkPath()
	if err != nil {
		return false, err
	}
	_, err = os.Stat(p)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	return err == nil, err
}
