//go:build !linux && !windows

package desktop

import (
	"context"
	"errors"
)

type semNotificacao struct{}

// NovoNotificador: there are no system notifications on this system.
func NovoNotificador(abrir func(thread string)) Notificador { return semNotificacao{} }

func (semNotificacao) Notificar(context.Context, Notificacao) error {
	return errors.New("sem notificações do sistema neste sistema")
}
