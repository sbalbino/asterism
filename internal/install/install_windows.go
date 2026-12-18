//go:build windows

package install

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"asterism/internal/autostart"
	"asterism/internal/desktop"
	"asterism/internal/home"
)

type paths struct{ bin, menu string }

func locate() (paths, error) {
	local, appData := os.Getenv("LOCALAPPDATA"), os.Getenv("APPDATA")
	if local == "" || appData == "" {
		return paths{}, errors.New("install: LOCALAPPDATA and APPDATA must be set")
	}
	return paths{
		bin:  filepath.Join(local, "Programs", "asterism", "asterism.exe"),
		menu: filepath.Join(appData, "Microsoft", "Windows", "Start Menu", "Programs", "asterism.lnk"),
	}, nil
}

func install(exe string, extraArgs []string) ([]string, error) {
	p, err := locate()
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
		if err := os.MkdirAll(filepath.Dir(p.bin), 0o755); err != nil {
			return nil, err
		}
		if err := home.WriteFileAtomic(p.bin, data, 0o755); err != nil {
			return nil, err
		}
		done = append(done, p.bin)
	}
	if err := autostart.CreateShortcut(p.menu, p.bin, append([]string{"app"}, extraArgs...)); err != nil {
		return nil, err
	}
	if err := autostart.Enable(p.bin, extraArgs); err != nil {
		return nil, err
	}
	if err := registerNotifications(p.bin, extraArgs); err != nil {
		return nil, err
	}
	return append(done, p.menu, "autostart", "notifications (HKCU: "+desktop.AppUserModelID+", "+desktop.ThreadURIPrefix+")"), nil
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
		if err == nil {
			done = append(done, path)
		}
		return err
	}
	// The binary first: if it is running, fail before undoing anything else.
	if removeBinary {
		if err := rm(p.bin); err != nil {
			return done, fmt.Errorf("cannot remove %s (close asterism and try again): %w", p.bin, err)
		}
	}
	if err := rm(p.menu); err != nil {
		return done, err
	}
	if on, _ := autostart.Enabled(); on {
		if err := autostart.Disable(); err != nil {
			return done, err
		}
		done = append(done, "autostart")
	}
	if err := unregisterNotifications(); err != nil {
		return done, err
	}
	return done, nil
}
