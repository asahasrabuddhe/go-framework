package view

import (
	"encoding/json/v2"
	"fmt"
	"html/template"
	"maps"
	"slices"
	"strings"
	"sync"
	"unicode"
	"unicode/utf8"
)

// merge renders a component's attributes with its defaults: the class and
// style it's given add to the defaults, and any other attribute replaces
// its default. A true value renders the attribute's bare name, as in
// disabled, and false leaves it out. Each value is escaped as {{...}} would
// escape it in that attribute, so a URL can't run script, and an event
// handler or style takes code only as a template.JS or template.CSS.
func merge(attrs, defaults map[string]any) (template.HTMLAttr, error) {
	merged := map[string][]any{}
	for name, value := range defaults {
		merged[name] = []any{value}
	}
	for name, value := range attrs {
		if (name == "class" || name == "style") && merged[name] != nil {
			merged[name] = append(merged[name], value)
			continue
		}
		merged[name] = []any{value}
	}

	var rendered []string
	for _, name := range slices.Sorted(maps.Keys(merged)) {
		if !validAttrName(name) {
			return "", fmt.Errorf("view: %q isn't a valid attribute name", name)
		}
		values := merged[name]
		if value, ok := values[0].(bool); ok && len(values) == 1 {
			if value {
				rendered = append(rendered, name)
			}
			continue
		}

		separator := " "
		if name == "style" {
			separator = "; "
			values = declarations(values)
		}
		escaped := make([]string, len(values))
		for i, value := range values {
			value, err := attrValue(name, value)
			if err != nil {
				return "", err
			}
			if name == "style" {
				value = strings.TrimSuffix(value, ";")
			}
			escaped[i] = value
		}
		rendered = append(rendered, name+`="`+strings.Join(escaped, separator)+`"`)
	}

	return template.HTMLAttr(strings.Join(rendered, " ")), nil
}

// declarations splits each plain string style into its declarations, which
// are escaped one at a time, as if the view wrote style="{{.A}}; {{.B}}".
// html/template's style filter rejects a semicolon, so a string holding
// two declarations would otherwise render as ZgotmplZ. A template.CSS is
// trusted as it is.
func declarations(styles []any) []any {
	var split []any
	for _, style := range styles {
		text, ok := style.(string)
		if !ok {
			split = append(split, style)
			continue
		}
		for declaration := range strings.SplitSeq(text, ";") {
			if declaration = strings.TrimSpace(declaration); declaration != "" {
				split = append(split, declaration)
			}
		}
	}

	return split
}

// validAttrName reports whether name is an HTML attribute name, which can't
// hold spaces, quotes, =, >, / or control characters. html/template also
// rejects <.
func validAttrName(name string) bool {
	return name != "" && utf8.ValidString(name) && !strings.ContainsFunc(name, func(r rune) bool {
		return unicode.IsControl(r) || strings.ContainsRune(" \"'<=>/", r)
	})
}

var attrTemplates sync.Map

// attrValue escapes value as html/template escapes {{.}} in an attribute
// named name, which filters URLs, scripts and styles by its own rules.
// Each part of a merged style is escaped alone, as if the view wrote
// style="{{.Default}}; {{.Given}}".
func attrValue(name string, value any) (string, error) {
	tmpl, ok := attrTemplates.Load(name)
	if !ok {
		// The delimiters are control characters, which a valid name can't hold.
		parsed, err := template.New(name).Delims("\x01", "\x02").Parse("<a " + name + "=\"\x01.\x02\">")
		if err != nil {
			return "", err
		}
		tmpl, _ = attrTemplates.LoadOrStore(name, parsed)
	}

	var out strings.Builder
	if err := tmpl.(*template.Template).Execute(&out, value); err != nil {
		return "", err
	}

	return strings.TrimSuffix(strings.TrimPrefix(out.String(), "<a "+name+`="`), `">`), nil
}

// toJSON encodes value as JSON, for an attribute that a script reads, such
// as Alpine's x-data.
func toJSON(value any) (string, error) {
	encoded, err := json.Marshal(value)

	return string(encoded), err
}

// mso wraps markup for Outlook on Windows in a conditional comment, which
// other mail clients skip. html/template drops the comments a view writes,
// so a view writes them with mso instead. The markup is written as it is,
// so give it only the view's own text, never data.
func mso(markup string) template.HTML {
	return template.HTML("<!--[if mso]>" + markup + "<![endif]-->")
}
