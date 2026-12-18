//go:build windows

package main

import (
	"unsafe"

	"golang.org/x/sys/windows"
)

// detachConsoleIfOwn closes the console window when the app was started by a
// double click or at logon (the console belongs to this process alone). Started
// from cmd, PowerShell or bash, the console is shared and stays.
func detachConsoleIfOwn() {
	k32 := windows.NewLazySystemDLL("kernel32.dll")
	proc := k32.NewProc("GetConsoleProcessList")
	var pids [2]uint32
	n, _, _ := proc.Call(uintptr(unsafe.Pointer(&pids[0])), uintptr(len(pids)))
	if n == 1 {
		k32.NewProc("FreeConsole").Call()
	}
}
