//go:build linux || windows

// Package desktop is what the web interface asks of the desktop: the icon in
// the notification area. It has no logic of the interface.
package desktop

import (
	"context"
	"runtime"

	"fyne.io/systray"
)

// Tray shows the asterism icon in the notification area, with the menu
// "Abrir" and "Sair", and blocks until ctx ends or "Sair" is chosen. The left
// click does the same as "Abrir". onOpen and onQuit run on their own goroutine.
//
// There is no cgo: on Linux it speaks StatusNotifierItem over D-Bus, and where
// the desktop has no host for it (GNOME without AppIndicator) the icon just
// does not show and Tray keeps waiting for ctx. It can run once per process.
func Tray(ctx context.Context, onOpen, onQuit func()) error {
	// The window and its message loop (Windows) live on the thread that calls Run.
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	done := make(chan struct{})
	go func() {
		select {
		case <-ctx.Done():
			systray.Quit()
		case <-done:
		}
	}()
	defer close(done)
	systray.Run(func() {
		systray.SetIcon(icon())
		systray.SetTitle("asterism")
		systray.SetTooltip("asterism")
		systray.SetOnTapped(func() { go onOpen() })
		abrir := systray.AddMenuItem("Abrir", "Abrir a interface web no navegador")
		sair := systray.AddMenuItem("Sair", "Fechar a interface web")
		go func() {
			for {
				select {
				case <-abrir.ClickedCh:
					go onOpen()
				case <-sair.ClickedCh:
					go onQuit()
				case <-ctx.Done():
					return
				}
			}
		}()
	}, nil)
	return nil
}
