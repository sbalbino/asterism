package web

import "os/exec"

// abrirNavegador opens url in the default browser (a variable so tests can
// replace it). No shell is involved.
var abrirNavegador = func(url string) error {
	cmd := exec.Command("rundll32", "url.dll,FileProtocolHandler", url)
	if err := cmd.Start(); err != nil {
		return err
	}
	go func() { _ = cmd.Wait() }()
	return nil
}
