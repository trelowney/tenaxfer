package engine

import (
	"errors"
	"fmt"
	"sync/atomic"
)

// User-facing text is written in English in the code; other languages live in catalogs
// (i18n_cs.go). Log messages stay English only.

var curLang atomic.Value // "en" | "cs"

func init() { curLang.Store("en") }

// SetLang switches the language of messages created from now on.
func SetLang(l string) {
	if _, ok := catalogs[l]; !ok {
		l = "en"
	}
	curLang.Store(l)
}

func Lang() string { return curLang.Load().(string) }

var catalogs = map[string]map[string]string{"en": nil, "cs": csCatalog}

// T translates an English source string (also a fmt format) into the current language.
func T(s string) string {
	if c := catalogs[Lang()]; c != nil {
		if t, ok := c[s]; ok {
			return t
		}
	}
	return s
}

// Tf = fmt.Sprintf over the translated format.
func Tf(format string, a ...any) string { return fmt.Sprintf(T(format), a...) }

// Errf = fmt.Errorf over the translated format (keeps %w wrapping).
func Errf(format string, a ...any) error { return fmt.Errorf(T(format), a...) }

// Err = errors.New over the translated text.
func Err(s string) error { return errors.New(T(s)) }

// tErr: a package-level error whose text follows the current language (errors.Is still works).
type tErr string

func (e tErr) Error() string { return T(string(e)) }
