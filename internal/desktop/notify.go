package desktop

import (
	"context"
	"regexp"
	"strings"
)

// AppUserModelID is the identity of asterism for the Windows toast and the id
// of the desktop entry on Linux (the notification is tied to the menu entry).
const AppUserModelID = "io.asterism.client"

// ProtocolScheme is the URL scheme the Windows toast activates: a click on it
// runs `asterism protocol URI`, which `install` registers in HKCU.
const ProtocolScheme = "asterism"

// ThreadURIPrefix starts the URI "asterism:thread/ID" of a thread.
const ThreadURIPrefix = ProtocolScheme + ":thread/"

var threadIDRe = regexp.MustCompile(`^[a-z0-9_]{1,80}$`)

// ThreadURI is the URI that opens thread id ("" opens the list).
func ThreadURI(id string) string { return ThreadURIPrefix + id }

// ValidThreadID says whether id is a thread id, [a-z0-9_]{1,80}.
func ValidThreadID(id string) bool { return threadIDRe.MatchString(id) }

// ThreadFromURI is the thread of a "asterism:thread/ID" URI ("asterism:thread/"
// alone is the list: "", true). The scheme and "thread/" are matched without
// regard to case, because Windows treats the scheme that way and hands the URI
// over as typed. Any other text, or an id that is not [a-z0-9_]{1,80}, is not
// ok: the URI comes from the system and any web page may have put it there.
func ThreadFromURI(s string) (id string, ok bool) {
	if len(s) < len(ThreadURIPrefix) || !strings.EqualFold(s[:len(ThreadURIPrefix)], ThreadURIPrefix) {
		return "", false
	}
	id = s[len(ThreadURIPrefix):]
	if id == "" {
		return "", true
	}
	return id, ValidThreadID(id)
}

// Notificacao is a system notification. Corpo carries the title only for a group
// thread (inbox.CorpoSeGrupo): the title of a direct thread is end-to-end
// encrypted and must not reach the notification service in clear. Thread is
// opened when the person clicks; "" opens the list.
type Notificacao struct {
	Titulo, Corpo, Thread string
}

// Notificador shows system notifications. The click is not part of the call: the
// implementation takes the function that opens a thread when it is built.
type Notificador interface {
	Notificar(ctx context.Context, n Notificacao) error
}
