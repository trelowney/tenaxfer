package engine

import (
	"errors"
	"path/filepath"
	"strings"
)

// Jména souborů posílá server (cizí data). Na Windows je "\" oddělovač a ":" disk → jméno typu
// `..\..\Startup\x.exe` by bez očištění zapsalo mimo cílovou složku.

var winReserved = map[string]bool{"CON": true, "PRN": true, "AUX": true, "NUL": true,
	"COM1": true, "COM2": true, "COM3": true, "COM4": true, "COM5": true, "COM6": true, "COM7": true, "COM8": true, "COM9": true,
	"LPT1": true, "LPT2": true, "LPT3": true, "LPT4": true, "LPT5": true, "LPT6": true, "LPT7": true, "LPT8": true, "LPT9": true}

// SafeName očistí jednu část cesty ze serveru na platné a neškodné jméno pro Windows.
func SafeName(n string) string {
	var b strings.Builder
	for _, r := range n {
		switch {
		case r < 32, strings.ContainsRune(`\/:*?"<>|`, r):
			b.WriteRune('_')
		default:
			b.WriteRune(r)
		}
	}
	s := strings.TrimRight(b.String(), ". ")
	if s == "" || s == "." || s == ".." {
		return "_"
	}
	base := strings.ToUpper(strings.SplitN(s, ".", 2)[0])
	if winReserved[strings.TrimSpace(base)] {
		s = "_" + s
	}
	return s
}

// SafeJoin: localDir + relativní cesta ze serveru (oddělená "/"), každá část očištěná,
// výsledek musí zůstat uvnitř localDir.
func SafeJoin(localDir, relSlash string) (string, error) {
	parts := []string{localDir}
	for _, c := range strings.Split(relSlash, "/") {
		if c == "" || c == "." || c == ".." {
			continue
		}
		parts = append(parts, SafeName(c))
	}
	if len(parts) == 1 {
		return "", errors.New("prázdné jméno souboru")
	}
	p := filepath.Join(parts...)
	rel, err := filepath.Rel(localDir, p)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.IsAbs(rel) {
		return "", errors.New("cesta ze serveru míří mimo cílovou složku – odmítnuto")
	}
	return p, nil
}
