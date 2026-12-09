package engine

import (
	"net/url"
	"strings"

	"golang.org/x/net/html"
)

// htmlForm: a <form> of a host page with the values it would send.
type htmlForm struct {
	id, action string
	fields     url.Values
}

// htmlForms: every form with its inputs (hidden, text, checked boxes; the submit buttons named method_free).
func htmlForms(page string) []htmlForm {
	z := html.NewTokenizer(strings.NewReader(page))
	var out []htmlForm
	var cur *htmlForm
	for {
		switch z.Next() {
		case html.ErrorToken:
			if cur != nil {
				out = append(out, *cur)
			}
			return out
		case html.StartTagToken, html.SelfClosingTagToken:
			t := z.Token()
			a := tokAttrs(t)
			switch t.Data {
			case "form":
				if cur != nil {
					out = append(out, *cur)
				}
				cur = &htmlForm{id: a["id"], action: a["action"], fields: url.Values{}}
			case "input", "button":
				if cur == nil || a["name"] == "" {
					continue
				}
				typ := strings.ToLower(a["type"])
				switch {
				case typ == "checkbox" || typ == "radio":
					if _, on := a["checked"]; on {
						cur.fields.Add(a["name"], valueOr(a, "on"))
					}
				case typ == "submit" || t.Data == "button":
					if a["name"] == "method_free" {
						cur.fields.Set(a["name"], valueOr(a, "Free Download"))
					}
				case typ == "file" || typ == "image":
				default:
					cur.fields.Add(a["name"], a["value"])
				}
			}
		case html.EndTagToken:
			if t := z.Token(); t.Data == "form" && cur != nil {
				out = append(out, *cur)
				cur = nil
			}
		}
	}
}

func valueOr(a map[string]string, d string) string {
	if v, ok := a["value"]; ok && v != "" {
		return v
	}
	return d
}

func tokAttrs(t html.Token) map[string]string {
	m := make(map[string]string, len(t.Attr))
	for _, a := range t.Attr {
		m[strings.ToLower(a.Key)] = a.Val
	}
	return m
}

// htmlAttrs: the attributes of one start tag given as text.
func htmlAttrs(tag string) map[string]string {
	z := html.NewTokenizer(strings.NewReader(tag))
	for {
		switch z.Next() {
		case html.ErrorToken:
			return map[string]string{}
		case html.StartTagToken, html.SelfClosingTagToken:
			return tokAttrs(z.Token())
		}
	}
}
