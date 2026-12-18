// Package autostart starts the asterism app at user logon.
package autostart

import "errors"

var errUnsupported = errors.New("autostart: unsupported on this OS")

// Enable registers exe to run as "exe app --hidden <extraArgs>" at logon.
func Enable(exe string, extraArgs []string) error { return enable(exe, extraArgs) }

// Disable removes the registration; it is not an error if there is none.
func Disable() error { return disable() }

// Enabled reports whether the registration exists.
func Enabled() (bool, error) { return enabled() }
