package home

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"runtime"
	"time"
)

// ErrNotRegistered means the home has no identity yet.
var ErrNotRegistered = errors.New("not registered")

// Identity is identity.json: who I am on which server, with my secrets.
type Identity struct {
	Server      string    `json:"server"`
	Fingerprint string    `json:"fingerprint"`
	Name        string    `json:"name"`
	Token       string    `json:"token"`
	SecretKey   string    `json:"secretKey"`
	PublicKey   string    `json:"publicKey"`
	CreatedAt   time.Time `json:"createdAt"`
}

const identityFile = "identity.json"

// LoadIdentity reads identity.json. On Unix it refuses a file readable by
// group or others, like ssh does.
func (h Home) LoadIdentity() (Identity, error) {
	p := h.path(identityFile)
	fi, err := os.Stat(p)
	if isNotExist(err) {
		return Identity{}, ErrNotRegistered
	}
	if err != nil {
		return Identity{}, err
	}
	if runtime.GOOS != "windows" && fi.Mode().Perm()&0o077 != 0 {
		return Identity{}, fmt.Errorf("%s has permissions %04o, too open; run: chmod 600 %s", p, fi.Mode().Perm(), p)
	}
	var id Identity
	if err := h.readJSON(&id, identityFile); err != nil {
		if isNotExist(err) {
			return Identity{}, ErrNotRegistered
		}
		return Identity{}, err
	}
	return id, nil
}

// SaveIdentity writes identity.json (0600). It refuses to overwrite, so a
// registration can never destroy an existing key; the check is atomic
// (hard link, or O_EXCL when links are unsupported), so two concurrent
// registrations cannot both succeed.
func (h Home) SaveIdentity(id Identity) error {
	data, err := json.MarshalIndent(id, "", "  ")
	if err != nil {
		return err
	}
	data = append(data, '\n')
	if err := h.ensure(); err != nil {
		return err
	}
	final := h.path(identityFile)
	exists := fmt.Errorf("%s already exists; refusing to overwrite", final)

	tmp, err := os.CreateTemp(h.Dir, identityFile+".tmp*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Chmod(0o600); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	err = os.Link(tmp.Name(), final)
	if err == nil {
		return nil
	}
	if errors.Is(err, os.ErrExist) {
		return exists
	}
	// Links unsupported on this filesystem: create exclusively in place.
	f, err2 := os.OpenFile(final, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if errors.Is(err2, os.ErrExist) {
		return exists
	}
	if err2 != nil {
		return err2
	}
	if _, err := f.Write(data); err != nil {
		f.Close()
		os.Remove(final)
		return err
	}
	if err := f.Close(); err != nil {
		os.Remove(final)
		return err
	}
	return nil
}
