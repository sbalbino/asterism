//go:build linux

package autostart

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestLinuxRoundTrip(t *testing.T) {
	cfg := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", cfg)

	if on, err := Enabled(); err != nil || on {
		t.Fatalf("initial: %v %v", on, err)
	}
	if err := Disable(); err != nil {
		t.Fatalf("disable when absent: %v", err)
	}
	if err := Enable("/opt/my app/asterism", []string{"--home", `/tmp/a "b"`}); err != nil {
		t.Fatal(err)
	}
	if on, err := Enabled(); err != nil || !on {
		t.Fatalf("after enable: %v %v", on, err)
	}
	data, err := os.ReadFile(filepath.Join(cfg, "autostart", "asterism.desktop"))
	if err != nil {
		t.Fatal(err)
	}
	want := "[Desktop Entry]\nType=Application\nName=asterism\n" +
		`Exec="/opt/my app/asterism" app --hidden "--home" "/tmp/a \\"b\\""` +
		"\nX-GNOME-Autostart-enabled=true\nNoDisplay=true\n"
	if string(data) != want {
		t.Fatalf("got:\n%s\nwant:\n%s", data, want)
	}
	if err := Disable(); err != nil {
		t.Fatal(err)
	}
	if on, _ := Enabled(); on {
		t.Fatal("still enabled")
	}
}

func TestLinuxRejectsLineBreak(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	if err := Enable("/x", []string{"a\nExec=evil"}); err == nil || !strings.Contains(err.Error(), "line break") {
		t.Fatalf("got %v", err)
	}
}

func TestLinuxExecEscapes(t *testing.T) {
	got, err := desktopEntry(`/a"b`, []string{"c`d", "e$f", `g\h`})
	if err != nil {
		t.Fatal(err)
	}
	want := `Exec="/a\\"b" app --hidden "c\\` + "`" + `d" "e\\$f" "g\\\\h"` + "\n"
	if !strings.Contains(got, want) {
		t.Fatalf("got:\n%s\nwant line:\n%s", got, want)
	}
}
