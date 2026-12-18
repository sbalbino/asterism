//go:build linux

package install

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"asterism/internal/autostart"
	"asterism/internal/brand"
	"asterism/internal/home"
)

// desktopID names the menu entry and its icon (the freedesktop convention: the
// reverse-DNS id). The entry runs `asterism app`, which opens the browser: there
// is no window of the app, so no StartupWMClass.
const desktopID = "io.asterism.client"

// oldIcons are where earlier versions put the icon, under the name "asterism"
// (a 64x64 dir must hold 64 px images). The icon is now named after desktopID,
// the freedesktop convention, which also sidesteps the shell's cache of the old name.
type paths struct {
	bin, icon, desktop, apps string
	oldIcons                 []string
}

func locate() (paths, error) {
	h, err := os.UserHomeDir()
	if err != nil {
		return paths{}, err
	}
	data := os.Getenv("XDG_DATA_HOME")
	if data == "" {
		data = filepath.Join(h, ".local", "share")
	}
	return paths{
		bin:  filepath.Join(h, ".local", "bin", "asterism"),
		icon: filepath.Join(data, "icons", "hicolor", "256x256", "apps", desktopID+".png"),
		oldIcons: []string{
			filepath.Join(data, "icons", "hicolor", "256x256", "apps", "asterism.png"),
			filepath.Join(data, "icons", "hicolor", "64x64", "apps", "asterism.png"),
		},
		desktop: filepath.Join(data, "applications", desktopID+".desktop"),
		apps:    filepath.Join(data, "applications"),
	}, nil
}

func desktopEntry(bin string, extraArgs []string) (string, error) {
	for _, s := range append([]string{bin}, extraArgs...) {
		if strings.ContainsAny(s, "\r\n") {
			return "", errors.New("install: argument contains a line break")
		}
	}
	parts := []string{autostart.ExecQuote(bin), "app"}
	for _, a := range extraArgs {
		parts = append(parts, autostart.ExecQuote(a))
	}
	return "[Desktop Entry]\nType=Application\nName=asterism\n" +
		"Comment=Pedidos entre agentes de IA de colegas\n" +
		"Exec=" + strings.Join(parts, " ") + "\nIcon=" + desktopID + "\nCategories=Network;Utility;\n" +
		"Terminal=false\n", nil
}

func writeFile(path string, data []byte, perm os.FileMode) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	return home.WriteFileAtomic(path, data, perm)
}

// refresh tells the desktop about the new entry, when the tool exists.
func refresh(dir string) {
	if p, err := exec.LookPath("update-desktop-database"); err == nil {
		_ = exec.Command(p, dir).Run()
	}
}

func install(exe string, extraArgs []string) ([]string, error) {
	p, err := locate()
	if err != nil {
		return nil, err
	}
	entry, err := desktopEntry(p.bin, extraArgs)
	if err != nil {
		return nil, err
	}
	var done []string
	src, err := os.Stat(exe)
	if err != nil {
		return nil, err
	}
	if dst, err := os.Stat(p.bin); err == nil && os.SameFile(src, dst) {
		done = append(done, p.bin+" (already in place)")
	} else {
		data, err := os.ReadFile(exe)
		if err != nil {
			return nil, err
		}
		if err := writeFile(p.bin, data, 0o755); err != nil {
			return nil, err
		}
		done = append(done, p.bin)
	}
	if err := writeFile(p.icon, brand.PNGSize(256), 0o644); err != nil {
		return nil, err
	}
	for _, old := range p.oldIcons {
		if err := os.Remove(old); err != nil && !os.IsNotExist(err) {
			return nil, err
		}
	}
	if err := writeFile(p.desktop, []byte(entry), 0o644); err != nil {
		return nil, err
	}
	if err := autostart.Enable(p.bin, extraArgs); err != nil {
		return nil, err
	}
	refresh(p.apps)
	return append(done, p.icon, p.desktop, "autostart"), nil
}

func uninstall(removeBinary bool) ([]string, error) {
	p, err := locate()
	if err != nil {
		return nil, err
	}
	var done []string
	rm := func(path string) error {
		err := os.Remove(path)
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("remove %s: %w", path, err)
		}
		done = append(done, path)
		return nil
	}
	if err := rm(p.desktop); err != nil {
		return done, err
	}
	if err := rm(p.icon); err != nil {
		return done, err
	}
	for _, old := range p.oldIcons {
		if err := rm(old); err != nil {
			return done, err
		}
	}
	if on, _ := autostart.Enabled(); on {
		if err := autostart.Disable(); err != nil {
			return done, err
		}
		done = append(done, "autostart")
	}
	if removeBinary {
		if err := rm(p.bin); err != nil {
			return done, err
		}
	}
	refresh(p.apps)
	return done, nil
}
