// Package install puts the asterism binary where the desktop can find it: a
// menu entry, an icon and the start at logon. It never touches the home
// (identity, profile, drafts).
package install

import "errors"

var errUnsupported = errors.New("install: unsupported on this OS")

// Install copies exe to the per-user location, registers the menu entry and
// turns the autostart on. extraArgs (for example --home DIR) go into both
// entries. It returns what it wrote.
func Install(exe string, extraArgs []string) ([]string, error) { return install(exe, extraArgs) }

// Uninstall removes the menu entry, the icon and the autostart, and the binary
// only when removeBinary is set. Missing pieces are not errors.
func Uninstall(removeBinary bool) ([]string, error) { return uninstall(removeBinary) }
