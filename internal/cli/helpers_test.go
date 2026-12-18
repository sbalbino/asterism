package cli_test

import (
	"testing"

	"asterism/internal/home"
)

func mustHome(t *testing.T, dir string) home.Home {
	t.Helper()
	return home.Home{Dir: dir}
}
