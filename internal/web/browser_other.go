//go:build !linux && !windows

package web

import "errors"

// abrirNavegador opens url in the default browser (a variable so tests can
// replace it). There is no opener on this system.
var abrirNavegador = func(url string) error {
	return errors.New("não sei abrir o navegador neste sistema; abra o link no navegador")
}
