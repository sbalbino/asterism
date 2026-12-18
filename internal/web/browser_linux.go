package web

import "os/exec"

// abrirNavegador opens url in the default browser (a variable so tests can
// replace it).
var abrirNavegador = func(url string) error {
	cmd := exec.Command("xdg-open", url)
	if err := cmd.Start(); err != nil {
		return err
	}
	go func() { _ = cmd.Wait() }()
	return nil
}
