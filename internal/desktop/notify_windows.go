//go:build windows

package desktop

import (
	"context"
	"encoding/base64"
	"fmt"
	"os"
	"os/exec"
	"syscall"
	"time"
	"unicode/utf16"
)

// toastScript shows the toast. The text of the notification goes in environment
// variables, never in the script: it is text of other people and a quote in it
// must not become code. The click is activationType="protocol": Windows runs the
// handler of asterism:thread/ID that `install` registered, which is
// `asterism protocol "%1"`.
const toastScript = `$ErrorActionPreference = 'Stop'
[Windows.UI.Notifications.ToastNotificationManager, Windows.UI.Notifications, ContentType = WindowsRuntime] | Out-Null
[Windows.Data.Xml.Dom.XmlDocument, Windows.Data.Xml.Dom.XmlDocument, ContentType = WindowsRuntime] | Out-Null
$xml = New-Object Windows.Data.Xml.Dom.XmlDocument
$xml.LoadXml('<toast><visual><binding template="ToastGeneric"><text/><text/></binding></visual></toast>')
$texts = $xml.GetElementsByTagName('text')
$texts.Item(0).InnerText = $env:ASTERISM_TOAST_TITLE
$texts.Item(1).InnerText = $env:ASTERISM_TOAST_BODY
$toast = $xml.DocumentElement
$toast.SetAttribute('activationType', 'protocol')
$toast.SetAttribute('launch', $env:ASTERISM_TOAST_URI)
$n = New-Object Windows.UI.Notifications.ToastNotification $xml
[Windows.UI.Notifications.ToastNotificationManager]::CreateToastNotifier($env:ASTERISM_TOAST_AUMID).Show($n)
`

const createNoWindow = 0x08000000

type notificadorToast struct{}

// NovoNotificador shows a toast through PowerShell (no dependency). The click
// goes by the protocol registered by `install`, not by this process, so abrir
// is not used.
func NovoNotificador(abrir func(thread string)) Notificador { return notificadorToast{} }

// toastCmd builds the command of the toast n: the script is passed encoded (UTF-16LE
// in base64), the texts in the environment.
func toastCmd(ctx context.Context, n Notificacao) *exec.Cmd {
	u16 := utf16.Encode([]rune(toastScript))
	b := make([]byte, 0, 2*len(u16))
	for _, c := range u16 {
		b = append(b, byte(c), byte(c>>8))
	}
	cmd := exec.CommandContext(ctx, "powershell.exe", "-NoProfile", "-NonInteractive", "-ExecutionPolicy", "Bypass",
		"-EncodedCommand", base64.StdEncoding.EncodeToString(b))
	uri := ThreadURI("") // the list
	if ValidThreadID(n.Thread) {
		uri = ThreadURI(n.Thread)
	}
	cmd.Env = append(os.Environ(),
		"ASTERISM_TOAST_TITLE="+n.Titulo, "ASTERISM_TOAST_BODY="+n.Corpo,
		"ASTERISM_TOAST_URI="+uri, "ASTERISM_TOAST_AUMID="+AppUserModelID)
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: createNoWindow}
	return cmd
}

func (notificadorToast) Notificar(ctx context.Context, n Notificacao) error {
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	// The output of PowerShell is dropped: it may echo the texts, and no title
	// or body goes to a log.
	if err := toastCmd(ctx, n).Run(); err != nil {
		return fmt.Errorf("toast: %w", err)
	}
	return nil
}
