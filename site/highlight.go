package main

import (
	"fmt"
	"html/template"
	"regexp"
	"strings"
)

var (
	yamlKeyRE = regexp.MustCompile(`^(\s*(?:- )?)([A-Za-z_.][\w./-]*)(:)(\s.*|)$`)
	flagRE    = regexp.MustCompile(`(^|\s)(--?[a-zA-Z][\w-]*)`)
	commentRE = regexp.MustCompile(`(^|\s)#.*$`)
)

// codeBlock returns a code sample with a copy button. title and link are
// optional and name the file the sample comes from.
func codeBlock(title, link, lang, text string) template.HTML {
	text = strings.Trim(text, "\n")
	var b strings.Builder
	b.WriteString(`<figure class="code">`)
	if title != "" {
		fmt.Fprintf(&b, `<figcaption><a href="%s">%s</a></figcaption>`,
			template.HTMLEscapeString(link), template.HTMLEscapeString(title))
	} else {
		fmt.Fprintf(&b, `<figcaption>%s</figcaption>`, caption(lang))
	}
	fmt.Fprintf(&b, `<pre tabindex="0"><code class="lang-%s">%s</code></pre></figure>`,
		template.HTMLEscapeString(lang), highlight(lang, text))
	return template.HTML(b.String()) // #nosec G203 -- every value is escaped above or by highlight
}

// caption names a sample that does not come from a file.
func caption(lang string) string {
	switch lang {
	case "bash":
		return "Terminal"
	case "yaml":
		return "YAML"
	default:
		return "Output"
	}
}

// highlight escapes text and marks comments, YAML keys and command flags.
// Removing the tags always gives back the escaped input.
func highlight(lang, text string) string {
	if lang != "yaml" && lang != "bash" {
		return template.HTMLEscapeString(text)
	}
	lines := strings.Split(text, "\n")
	for i, line := range lines {
		comment := ""
		if at := commentRE.FindStringIndex(line); at != nil && !inQuotes(line[:at[0]]) {
			line, comment = line[:at[0]], line[at[0]:]
		}
		if lang == "yaml" {
			line = highlightKey(line)
		} else {
			line = flagRE.ReplaceAllString(template.HTMLEscapeString(line), `$1<span class="f">$2</span>`)
		}
		if comment != "" {
			line += `<span class="c">` + template.HTMLEscapeString(comment) + `</span>`
		}
		lines[i] = line
	}
	return strings.Join(lines, "\n")
}

func highlightKey(line string) string {
	m := yamlKeyRE.FindStringSubmatch(line)
	if m == nil {
		return template.HTMLEscapeString(line)
	}
	return m[1] + `<span class="k">` + m[2] + `</span>` + m[3] + template.HTMLEscapeString(m[4])
}

// inQuotes reports whether a quote opened in s is still open at its end.
func inQuotes(s string) bool {
	var open rune
	for _, r := range s {
		switch {
		case open == 0 && (r == '"' || r == '\''):
			open = r
		case r == open:
			open = 0
		}
	}
	return open != 0
}
