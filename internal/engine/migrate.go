package engine

import (
	"errors"
	"os"
)

// The app was called Spojka up to v0.4.1. Partial transfers of that version carry the
// ".spojka-part" suffix; they are taken over (renamed) so nothing is downloaded twice.

// adoptLegacyLocalPart: a download's partial file under the old suffix → the new name.
func adoptLegacyLocalPart(it *Item) {
	old := it.Local + legacyPartExt
	if _, err := os.Stat(it.TempLocal()); !errors.Is(err, os.ErrNotExist) {
		return
	}
	if _, err := os.Stat(old); err != nil {
		return
	}
	if err := os.Rename(old, it.TempLocal()); err != nil {
		logf("%s: cannot adopt legacy partial file %s: %v", it.Remote, old, err)
		return
	}
	logf("%s: adopted legacy partial file %s", it.Remote, old)
}
