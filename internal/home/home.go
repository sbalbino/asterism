// Package home is the user's asterism directory: identity (0600), cursor
// state, dismissed requests, profile and drafts.
package home

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
)

// Home is the directory holding every local file of one asterism user.
type Home struct{ Dir string }

// Resolve picks the directory: flag > ASTERISM_HOME > os.UserConfigDir()/asterism.
func Resolve(flagValue string, getenv func(string) string) (Home, error) {
	dir := flagValue
	if dir == "" && getenv != nil {
		dir = getenv("ASTERISM_HOME")
	}
	if dir == "" {
		base, err := os.UserConfigDir()
		if err != nil {
			return Home{}, fmt.Errorf("locate config dir: %w", err)
		}
		dir = filepath.Join(base, "asterism")
	}
	abs, err := filepath.Abs(dir)
	if err != nil {
		return Home{}, err
	}
	return Home{Dir: abs}, nil
}

func (h Home) path(elem ...string) string {
	return filepath.Join(append([]string{h.Dir}, elem...)...)
}

func (h Home) ensure(sub ...string) error {
	return os.MkdirAll(h.path(sub...), 0o700)
}

// writeJSON writes v as 0600 JSON, creating the directory (0700) first.
func (h Home) writeJSON(v any, elem ...string) error {
	data, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	if err := h.ensure(elem[:len(elem)-1]...); err != nil {
		return err
	}
	return WriteFileAtomic(h.path(elem...), append(data, '\n'), 0o600)
}

// readJSON decodes the file into v; a missing file returns an error satisfying
// errors.Is(err, os.ErrNotExist).
func (h Home) readJSON(v any, elem ...string) error {
	p := h.path(elem...)
	data, err := os.ReadFile(p)
	if err != nil {
		return err
	}
	if err := json.Unmarshal(data, v); err != nil {
		return fmt.Errorf("parse %s: %w", p, err)
	}
	return nil
}

var errNotExist = os.ErrNotExist

func isNotExist(err error) bool { return errors.Is(err, errNotExist) }
