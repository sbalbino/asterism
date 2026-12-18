//go:build !linux && !windows

package web

import "net/netip"

// platformUsers: there is no lookup on this system, so no check.
func platformUsers() (peer func(local, remote netip.AddrPort) (string, error), self func() (string, error)) {
	return nil, nil
}
