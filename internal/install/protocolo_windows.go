//go:build windows

package install

import (
	"errors"

	"golang.org/x/sys/windows/registry"

	"asterism/internal/desktop"
)

const (
	aumidKey    = `Software\Classes\AppUserModelId\` + desktop.AppUserModelID
	protocolKey = `Software\Classes\` + desktop.ProtocolScheme
)

// registerNotifications writes, in HKCU (no administrator), what the toast of
// the web interface needs: the AppUserModelID that names the notifications and
// the handler of asterism:thread/ID, that opens the thread in the browser.
func registerNotifications(bin string, extraArgs []string) error {
	k, _, err := registry.CreateKey(registry.CURRENT_USER, aumidKey, registry.SET_VALUE)
	if err != nil {
		return err
	}
	err = k.SetStringValue("DisplayName", "asterism")
	k.Close()
	if err != nil {
		return err
	}
	k, _, err = registry.CreateKey(registry.CURRENT_USER, protocolKey, registry.SET_VALUE)
	if err != nil {
		return err
	}
	if err = k.SetStringValue("", "URL:asterism"); err == nil {
		err = k.SetStringValue("URL Protocol", "")
	}
	k.Close()
	if err != nil {
		return err
	}
	k, _, err = registry.CreateKey(registry.CURRENT_USER, protocolKey+`\shell\open\command`, registry.SET_VALUE)
	if err != nil {
		return err
	}
	defer k.Close()
	return k.SetStringValue("", ProtocolCommand(bin, extraArgs))
}

// unregisterNotifications removes the keys of registerNotifications; a missing one is not an error.
func unregisterNotifications() error {
	var first error
	for _, key := range []string{
		protocolKey + `\shell\open\command`, protocolKey + `\shell\open`, protocolKey + `\shell`, protocolKey, aumidKey,
	} {
		if err := registry.DeleteKey(registry.CURRENT_USER, key); err != nil && !errors.Is(err, registry.ErrNotExist) && first == nil {
			first = err
		}
	}
	return first
}
