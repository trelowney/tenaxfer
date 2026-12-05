//go:build windows

package engine

import (
	"errors"

	"github.com/danieljoos/wincred"
)

// WinSecrets ukládá do Správce pověření Windows (Ovládací panely → Správce pověření → Obecná pověření, "Spojka:<id>").
type WinSecrets struct{}

func target(id string) string { return "Spojka:" + id }

func (WinSecrets) Get(id string) (string, error) {
	c, err := wincred.GetGenericCredential(target(id))
	if err != nil {
		if errors.Is(err, wincred.ErrElementNotFound) {
			return "", nil
		}
		return "", err
	}
	return string(c.CredentialBlob), nil
}

func (WinSecrets) Set(id, v string) error {
	c := wincred.NewGenericCredential(target(id))
	c.CredentialBlob = []byte(v)
	c.Persist = wincred.PersistLocalMachine
	return c.Write()
}

func (WinSecrets) Delete(id string) error {
	c, err := wincred.GetGenericCredential(target(id))
	if err != nil {
		return nil
	}
	return c.Delete()
}

func PlatformSecrets() Secrets { return WinSecrets{} }
