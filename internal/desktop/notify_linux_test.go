//go:build linux

package desktop

import (
	"errors"
	"testing"
	"time"

	"github.com/godbus/dbus/v5"
)

const donoTeste = ":1.42"

func sinal(nome string, corpo ...any) *dbus.Signal {
	return &dbus.Signal{Sender: donoTeste, Name: notifIface + "." + nome, Body: corpo}
}

func comDono(d *notificadorDBus) *notificadorDBus {
	d.dono = func() (string, error) { return donoTeste, nil }
	return d
}

// TestActionInvoked: o clique ("default") abre a thread da notificação; outra ação, id
// desconhecido ou corpo malformado não abrem; o fechamento esquece o id.
func TestActionInvoked(t *testing.T) {
	abertas := make(chan string, 4)
	d := comDono(&notificadorDBus{abrir: func(th string) { abertas <- th }, ids: map[uint32]string{}})
	d.lembrar(7, "t1")
	d.lembrar(8, "") // o resumo: abre a lista

	d.tratar(sinal("ActionInvoked", uint32(7), "default"))
	if got := <-abertas; got != "t1" {
		t.Fatalf("abriu %q", got)
	}
	d.tratar(sinal("ActionInvoked", uint32(8), "default"))
	if got := <-abertas; got != "" {
		t.Fatalf("resumo abriu %q", got)
	}
	d.tratar(sinal("ActionInvoked", uint32(7), "outra"))
	d.tratar(sinal("ActionInvoked", uint32(99), "default"))
	d.tratar(sinal("ActionInvoked", "x", "default"))
	d.tratar(sinal("ActionInvoked", uint32(7)))
	d.tratar(nil)
	// o sinal de outro processo do barramento (remetente que não é o dono do serviço) não vale
	falso := sinal("ActionInvoked", uint32(7), "default")
	falso.Sender = ":1.666"
	d.tratar(falso)
	falso.Sender = ""
	d.tratar(falso)
	fechou := sinal("NotificationClosed", uint32(7), uint32(2))
	fechou.Sender = ":1.666"
	d.tratar(fechou) // não esquece o id
	d.tratar(sinal("NotificationClosed", uint32(7), uint32(2)))
	d.tratar(sinal("ActionInvoked", uint32(7), "default")) // esquecida
	d.dono = nil                                           // sem como conferir o dono, nada vale
	d.lembrar(9, "t9")
	d.tratar(sinal("ActionInvoked", uint32(9), "default"))
	d.dono = func() (string, error) { return "", errors.New("sem dono") }
	d.tratar(sinal("ActionInvoked", uint32(9), "default"))
	select {
	case got := <-abertas:
		t.Fatalf("abriu a mais: %q", got)
	case <-time.After(50 * time.Millisecond):
	}
}

func TestLembrarLimita(t *testing.T) {
	d := &notificadorDBus{ids: map[uint32]string{}}
	for i := uint32(1); i <= maxPendentes+10; i++ {
		d.lembrar(i, "t")
	}
	if len(d.ids) != maxPendentes {
		t.Fatalf("lembradas = %d", len(d.ids))
	}
	if _, ok := d.ids[1]; ok {
		t.Error("a mais antiga ficou")
	}
	if _, ok := d.ids[maxPendentes+10]; !ok {
		t.Error("a mais nova se perdeu")
	}
}

func TestArgsNotificar(t *testing.T) {
	a := argsNotificar(Notificacao{Titulo: "T", Corpo: "C", Thread: "x"})
	if len(a) != 8 || a[3] != "T" || a[4] != "C" {
		t.Fatalf("args = %v", a)
	}
	acoes, _ := a[5].([]string)
	if len(acoes) != 2 || acoes[0] != "default" {
		t.Errorf("ações = %v", a[5])
	}
	for _, v := range a {
		if s, ok := v.(string); ok && s == "x" {
			t.Error("o id da thread vai ao serviço de notificações")
		}
	}
}
