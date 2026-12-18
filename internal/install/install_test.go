//go:build linux

package install

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func setup(t *testing.T) (root, exe string) {
	root = t.TempDir()
	t.Setenv("HOME", root)
	t.Setenv("XDG_DATA_HOME", filepath.Join(root, "data"))
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(root, "config"))
	exe = filepath.Join(t.TempDir(), "asterism-test")
	if err := os.WriteFile(exe, []byte("#!/bin/true\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	return
}

func exists(p string) bool { _, err := os.Stat(p); return err == nil }

func TestInstallUninstall(t *testing.T) {
	root, exe := setup(t)
	bin := filepath.Join(root, ".local", "bin", "asterism")
	icon := filepath.Join(root, "data", "icons", "hicolor", "256x256", "apps", "io.asterism.client.png")
	desk := filepath.Join(root, "data", "applications", "io.asterism.client.desktop")
	auto := filepath.Join(root, "config", "autostart", "asterism.desktop")

	olds := []string{
		filepath.Join(root, "data", "icons", "hicolor", "64x64", "apps", "asterism.png"),
		filepath.Join(root, "data", "icons", "hicolor", "256x256", "apps", "asterism.png"),
	}
	plant := func() {
		for _, o := range olds {
			os.MkdirAll(filepath.Dir(o), 0o755)
			os.WriteFile(o, []byte("old"), 0o644)
		}
	}
	plant()
	if _, err := Install(exe, []string{"--home", "/tmp/my home"}); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{bin, icon, desk, auto} {
		if !exists(p) {
			t.Fatalf("%s missing", p)
		}
	}
	for _, o := range olds {
		if exists(o) {
			t.Errorf("install left the old icon %s", o)
		}
	}
	if fi, _ := os.Stat(bin); fi.Mode().Perm() != 0o755 {
		t.Errorf("binary mode %v", fi.Mode().Perm())
	}
	b, _ := os.ReadFile(desk)
	for _, want := range []string{"Type=Application", "Name=asterism", "Exec=\"" + bin + "\" app \"--home\" \"/tmp/my home\"",
		"Icon=io.asterism.client\n", "Categories=Network;Utility;", "Terminal=false", "Comment="} {
		if !strings.Contains(string(b), want) {
			t.Errorf("desktop entry lacks %q:\n%s", want, b)
		}
	}
	if a, _ := os.ReadFile(auto); !strings.Contains(string(a), bin) || !strings.Contains(string(a), "--hidden") {
		t.Errorf("autostart = %s", a)
	}

	// installing again, and from the installed binary itself, works
	if _, err := Install(exe, nil); err != nil {
		t.Fatal(err)
	}
	if out, err := Install(bin, nil); err != nil || !strings.Contains(out[0], "already in place") {
		t.Fatalf("self install = %v %v", out, err)
	}

	// uninstall keeps the binary unless asked, and is idempotent
	home := filepath.Join(root, "cfg-home", "identity.json")
	os.MkdirAll(filepath.Dir(home), 0o700)
	os.WriteFile(home, []byte("{}"), 0o600)
	plant() // leftovers from a previous version
	for i := 0; i < 2; i++ {
		if _, err := Uninstall(false); err != nil {
			t.Fatal(err)
		}
	}
	for _, p := range append([]string{icon, desk, auto}, olds...) {
		if exists(p) {
			t.Errorf("%s still there", p)
		}
	}
	if !exists(bin) || !exists(home) {
		t.Fatal("uninstall removed the binary or the home")
	}
	if _, err := Uninstall(true); err != nil || exists(bin) {
		t.Fatalf("--remove-binary: %v", err)
	}
}
