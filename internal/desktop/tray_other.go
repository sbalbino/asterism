//go:build !linux && !windows

// Package desktop is what the web interface asks of the desktop: the icon in
// the notification area. It has no logic of the interface.
package desktop

import (
	"context"
	"errors"
)

// Tray: there is no icon in the notification area on this system.
func Tray(context.Context, func(), func()) error {
	return errors.New("sem bandeja neste sistema")
}
