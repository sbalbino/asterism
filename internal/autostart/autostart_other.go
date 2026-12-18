//go:build !linux && !windows

package autostart

func enable(string, []string) error { return errUnsupported }
func disable() error                { return errUnsupported }
func enabled() (bool, error)        { return false, errUnsupported }
