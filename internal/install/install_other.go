//go:build !linux && !windows

package install

func install(string, []string) ([]string, error) { return nil, errUnsupported }

func uninstall(bool) ([]string, error) { return nil, errUnsupported }
