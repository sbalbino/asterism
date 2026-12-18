//go:build linux

package desktop

import (
	"context"
	"errors"
	"sync"

	"github.com/godbus/dbus/v5"
)

const (
	notifDest  = "org.freedesktop.Notifications"
	notifPath  = "/org/freedesktop/Notifications"
	notifIface = "org.freedesktop.Notifications"

	maxPendentes = 64 // notificações lembradas para o clique
)

// notificadorDBus speaks org.freedesktop.Notifications over the session bus
// (no cgo). The action "default" is the click on the notification; the signal
// ActionInvoked brings the id back and the id maps to the thread to open.
type notificadorDBus struct {
	abrir func(thread string)

	mu     sync.Mutex
	conn   *dbus.Conn
	sinais chan *dbus.Signal
	dono   func() (string, error) // the unique name that owns org.freedesktop.Notifications now
	ids    map[uint32]string      // notification id -> thread
	ordem  []uint32               // oldest first, to forget the old ones
}

// NovoNotificador sends system notifications over D-Bus. abrir runs, on its
// own goroutine, with the thread of the notification the person clicked.
func NovoNotificador(abrir func(thread string)) Notificador {
	return &notificadorDBus{abrir: abrir, ids: map[uint32]string{}}
}

// argsNotificar are the arguments of Notify after the destination: app name,
// replaces_id, icon, summary, body, actions, hints and expire timeout.
func argsNotificar(n Notificacao) []any {
	return []any{
		"asterism", uint32(0), AppUserModelID, n.Titulo, n.Corpo,
		[]string{"default", "Abrir"},
		map[string]dbus.Variant{
			"desktop-entry": dbus.MakeVariant(AppUserModelID),
			"category":      dbus.MakeVariant("im.received"),
		},
		int32(-1),
	}
}

// conectar returns the connection of the session bus, opening it (and the
// listener of the signals) when there is none or it was lost.
func (d *notificadorDBus) conectar() (*dbus.Conn, error) {
	if d.conn != nil && d.conn.Connected() {
		return d.conn, nil
	}
	c, err := dbus.ConnectSessionBus()
	if err != nil {
		return nil, err
	}
	// Only the signals of the notification service: another process of the bus
	// must not be able to forge an ActionInvoked. The sender is also checked on
	// each signal (tratar), against the unique name of the owner.
	if err := c.AddMatchSignal(dbus.WithMatchSender(notifDest), dbus.WithMatchObjectPath(notifPath), dbus.WithMatchInterface(notifIface)); err != nil {
		c.Close()
		return nil, err
	}
	sinais := make(chan *dbus.Signal, 16)
	c.Signal(sinais)
	d.conn, d.sinais = c, sinais
	d.dono = func() (string, error) {
		var owner string
		err := c.BusObject().Call("org.freedesktop.DBus.GetNameOwner", 0, notifDest).Store(&owner)
		return owner, err
	}
	go d.escutar(sinais)
	return c, nil
}

// escutar runs until the connection closes (the channel is closed then).
func (d *notificadorDBus) escutar(sinais <-chan *dbus.Signal) {
	for s := range sinais {
		d.tratar(s)
	}
}

// tratar handles ActionInvoked (opens the thread) and NotificationClosed
// (forgets the id).
func (d *notificadorDBus) tratar(s *dbus.Signal) {
	if s == nil || len(s.Body) < 2 || !d.doDono(s.Sender) {
		return
	}
	id, ok := s.Body[0].(uint32)
	if !ok {
		return
	}
	switch s.Name {
	case notifIface + ".ActionInvoked":
		if key, _ := s.Body[1].(string); key != "default" {
			return
		}
		d.mu.Lock()
		thread, known := d.ids[id]
		d.mu.Unlock()
		if known && d.abrir != nil {
			go d.abrir(thread)
		}
	case notifIface + ".NotificationClosed":
		d.mu.Lock()
		delete(d.ids, id)
		d.mu.Unlock()
	}
}

// doDono says whether sender is the unique name that owns the notification
// service now. Without a way to know it, nothing is accepted.
func (d *notificadorDBus) doDono(sender string) bool {
	d.mu.Lock()
	dono := d.dono
	d.mu.Unlock()
	if dono == nil || sender == "" {
		return false
	}
	owner, err := dono()
	return err == nil && owner == sender
}

// lembrar maps the id of a notification to its thread, forgetting the oldest
// beyond maxPendentes.
func (d *notificadorDBus) lembrar(id uint32, thread string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if _, ok := d.ids[id]; !ok {
		d.ordem = append(d.ordem, id)
	}
	d.ids[id] = thread
	for len(d.ordem) > maxPendentes {
		delete(d.ids, d.ordem[0])
		d.ordem = d.ordem[1:]
	}
}

// Notificar shows n. On a failure the connection is dropped, so the next call
// opens a new one (the session bus may have been restarted).
func (d *notificadorDBus) Notificar(ctx context.Context, n Notificacao) error {
	d.mu.Lock()
	c, err := d.conectar()
	d.mu.Unlock()
	if err != nil {
		return err
	}
	var id uint32
	call := c.Object(notifDest, notifPath).CallWithContext(ctx, notifIface+".Notify", 0, argsNotificar(n)...)
	if call.Err != nil {
		d.mu.Lock()
		if d.conn == c {
			c.Close()
			d.conn = nil
		}
		d.mu.Unlock()
		return call.Err
	}
	if err := call.Store(&id); err != nil {
		return err
	}
	if id == 0 {
		return errors.New("o serviço de notificações não devolveu um id")
	}
	d.lembrar(id, n.Thread)
	return nil
}

// Close drops the connection to the bus.
func (d *notificadorDBus) Close() error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.conn == nil {
		return nil
	}
	err := d.conn.Close()
	d.conn = nil
	return err
}
