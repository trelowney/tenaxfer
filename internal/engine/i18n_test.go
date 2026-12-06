package engine

import (
	"encoding/json"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"testing"
)

// Every string passed to T / Tf / Err / Errf / tErr (Go) and t() (UI) must have a Czech translation.
func TestCzechCatalogComplete(t *testing.T) {
	var files []string
	for _, g := range []string{"*.go", "../../*.go"} {
		m, _ := filepath.Glob(g)
		files = append(files, m...)
	}
	fns := map[string]bool{"T": true, "Tf": true, "Err": true, "Errf": true, "tErr": true}
	n := 0
	for _, f := range files {
		af, err := parser.ParseFile(token.NewFileSet(), f, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		ast.Inspect(af, func(x ast.Node) bool {
			c, ok := x.(*ast.CallExpr)
			if !ok || len(c.Args) == 0 {
				return true
			}
			name := ""
			switch fn := c.Fun.(type) {
			case *ast.Ident:
				name = fn.Name
			case *ast.SelectorExpr:
				if id, ok := fn.X.(*ast.Ident); ok && id.Name == "engine" {
					name = fn.Sel.Name
				}
			}
			lit, ok := c.Args[0].(*ast.BasicLit)
			if !fns[name] || !ok || lit.Kind != token.STRING {
				return true
			}
			s, _ := strconv.Unquote(lit.Value)
			n++
			if _, ok := csCatalog[s]; !ok {
				t.Errorf("%s: no Czech translation for %q", filepath.Base(f), s)
			}
			return true
		})
	}
	if n < 100 {
		t.Fatalf("found only %d translatable strings – the scan is broken", n)
	}

	// UI: t("…") in app.js → I18N.cs in i18n-cs.js
	js, err := os.ReadFile("../../frontend/dist/app.js")
	if err != nil {
		t.Fatal(err)
	}
	cs, err := os.ReadFile("../../frontend/dist/i18n-cs.js")
	if err != nil {
		t.Fatal(err)
	}
	i, j := regexp.MustCompile(`\{`).FindIndex(cs), len(cs)
	for j > 0 && cs[j-1] != '}' {
		j--
	}
	var cat map[string]string
	if err := json.Unmarshal(cs[i[0]:j], &cat); err != nil {
		t.Fatal("i18n-cs.js:", err)
	}
	same := map[string]bool{"Stop": true, "Port": true, "Region": true, "Server": true, "OK": true}
	keys := regexp.MustCompile(`\bt\(("(?:[^"\\]|\\.)*")`).FindAllSubmatch(js, -1)
	for _, k := range keys {
		var s string
		if json.Unmarshal(k[1], &s) != nil {
			continue
		}
		if _, ok := cat[s]; !ok && !same[s] {
			t.Errorf("app.js: no Czech translation for %q", s)
		}
	}
	if len(keys) < 300 {
		t.Fatalf("found only %d UI strings – the scan is broken", len(keys))
	}
}

// Messages follow the chosen language.
func TestLangSwitch(t *testing.T) {
	defer SetLang("en")
	SetLang("cs")
	if Err("unknown server").Error() != "neznámý server" || ErrUnsupported.Error() != "tenhle typ serveru to neumí" {
		t.Fatal("Czech not applied")
	}
	SetLang("en")
	if Tf("%s already exists", "x") != "x already exists" {
		t.Fatal("English broken")
	}
}
