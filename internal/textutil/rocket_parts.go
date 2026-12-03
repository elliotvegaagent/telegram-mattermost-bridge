package textutil

import (
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/elliotvegaagent/telegram-mattermost-bridge/internal/model"
	"github.com/yuin/goldmark/ast"
	extast "github.com/yuin/goldmark/extension/ast"
	"github.com/yuin/goldmark/text"
)

// RocketParts splits the source tree before rendering each independently valid
// Rocket.Chat message. It never cuts already-rendered formatting delimiters.
func RocketParts(e model.Event, quote string, warnings []string, limit int) []string {
	full := Render(e, model.RocketChat, quote, true)
	warning := ""
	if len(warnings) > 0 {
		warning = "⚠️ " + mmMention.ReplaceAllString(rcLiteral.Replace(strings.Join(warnings, "; ")), "@\u200b$1")
		full += "\n\n" + warning
	}
	if utf8.RuneCountInString(full) <= limit {
		return []string{full}
	}
	body := strings.TrimSpace(e.Text)
	if quote != "" {
		quote = truncateRunes(strings.TrimSpace(strings.ReplaceAll(quote, "\n", " ")), 240)
		body = fmt.Sprintf("↩ Ответ на несвязанное сообщение: «%s»\n\n%s", quote, body)
	}
	author := mmMention.ReplaceAllString(rcLiteral.Replace(e.AuthorName), "@\u200b$1")
	header := "_" + author + ":_\n\n"
	// Ordinary platform display names are short. Bound pathological prefixes so
	// they cannot make every chunk exceed the destination's hard limit.
	if utf8.RuneCountInString(header) > limit/3 {
		header = "_" + rcLiteral.Replace(truncateRunes(e.AuthorName, limit/8)) + ":_\n\n"
		header = mmMention.ReplaceAllString(header, "@\u200b$1")
	}
	budget := max(32, limit-32-utf8.RuneCountInString(header))
	source := []byte(body)
	root := rocketMarkdown.Parser().Parse(text.NewReader(source))
	parts := splitRocketNode(root, source, budget)
	if warning != "" {
		parts = append(parts, literalParts(warning, budget, true)...)
	}
	bounded := make([]string, 0, len(parts))
	for _, p := range parts {
		if utf8.RuneCountInString(p) > budget {
			bounded = append(bounded, literalParts(rcLiteral.Replace(p), budget, true)...)
		} else {
			bounded = append(bounded, p)
		}
	}
	parts = bounded
	if len(parts) == 0 {
		parts = []string{""}
	}
	parts[0] = header + parts[0]
	for i := range parts {
		parts[i] = fmt.Sprintf("(%d/%d)\n%s", i+1, len(parts), parts[i])
	}
	return parts
}

func splitRocketNode(n ast.Node, source []byte, budget int) []string {
	rendered := renderRocketNode(n, source)
	if utf8.RuneCountInString(rendered) <= budget {
		return []string{rendered}
	}
	children := func(limit int) []string {
		var parts []string
		for c := n.FirstChild(); c != nil; c = c.NextSibling() {
			parts = append(parts, splitRocketNode(c, source, limit)...)
		}
		return parts
	}
	wrapped := func(open, close string) []string {
		available := budget - utf8.RuneCountInString(open+close)
		if available < 8 {
			return literalParts(rcLiteral.Replace(rendered), budget, true)
		}
		parts := children(available)
		for i, p := range parts {
			// Markdown emphasis cannot open/close next to whitespace. Preserve that
			// whitespace outside the delimiters, instead of dropping source characters.
			left := p[:len(p)-len(strings.TrimLeft(p, " \t\n"))]
			right := p[len(strings.TrimRight(p, " \t\n")):]
			core := strings.Trim(p, " \t\n")
			if core == "" {
				parts[i] = p
			} else {
				parts[i] = left + open + core + close + right
			}
		}
		return parts
	}
	switch v := n.(type) {
	case *ast.Document, *ast.ListItem:
		return packRocketParts(children(budget), "\n\n", budget)
	case *ast.Paragraph, *ast.TextBlock:
		return packRocketParts(children(budget), "", budget)
	case *ast.Text, *ast.String, *ast.RawHTML, *ast.HTMLBlock:
		return literalParts(rendered, budget, true)
	case *ast.Emphasis:
		d := "_"
		if v.Level == 2 {
			d = "*"
		}
		return wrapped(d, d)
	case *extast.Strikethrough:
		return wrapped("~", "~")
	case *ast.FencedCodeBlock:
		code := strings.TrimSuffix(string(v.Lines().Value(source)), "\n")
		return fencedParts(code, string(v.Language(source)), budget)
	case *ast.CodeBlock:
		return fencedParts(strings.TrimSuffix(string(v.Lines().Value(source)), "\n"), "", budget)
	case *ast.CodeSpan:
		count := 0
		for count < len(rendered) && rendered[count] == '`' {
			count++
		}
		if count == 0 {
			return literalParts(rendered, budget, true)
		}
		if 2*count+8 >= budget {
			return literalParts(rcLiteral.Replace(rendered), budget, true)
		}
		fence := rendered[:count]
		code := rendered[count : len(rendered)-count]
		pieces := literalParts(code, max(1, budget-2*count), false)
		for i := range pieces {
			pieces[i] = fence + pieces[i] + fence
		}
		return pieces
	case *ast.Link:
		skeleton := rocketLink("", string(v.Destination))
		if !strings.HasPrefix(skeleton, "[](") {
			return children(budget)
		}
		if utf8.RuneCountInString(skeleton)+8 >= budget {
			parts := children(budget)
			return append(parts, literalParts(rcLiteral.Replace(string(v.Destination)), budget, true)...)
		}
		return wrapped("[", skeleton[1:])
	case *ast.Blockquote:
		// Prefix cost depends on line count. The conservative bound also permits
		// nested quotes and code blocks containing many short lines.
		parts := children(max(16, budget/3-2))
		for i, p := range parts {
			parts[i] = "> " + strings.ReplaceAll(p, "\n", "\n> ")
		}
		return parts
	case *ast.Heading:
		parts := children(budget - v.Level - 1)
		for i := range parts {
			parts[i] = strings.Repeat("#", v.Level) + " " + parts[i]
		}
		return parts
	case *ast.List:
		var parts []string
		index := v.Start
		for c := v.FirstChild(); c != nil; c = c.NextSibling() {
			prefix := "- "
			if v.IsOrdered() {
				prefix = fmt.Sprintf("%d. ", index)
				index++
			}
			for _, p := range splitRocketNode(c, source, max(16, budget/(len(prefix)+1)-len(prefix))) {
				parts = append(parts, prefix+strings.ReplaceAll(p, "\n", "\n"+strings.Repeat(" ", len(prefix))))
			}
		}
		return parts
	default:
		// Unusually large tables/extension nodes remain readable as literal blocks;
		// sending malformed partial table syntax would lose cell structure.
		return fencedParts(rendered, "", budget)
	}
}
func fencedParts(code, language string, budget int) []string {
	fence := strings.Repeat("`", max(3, maxBackticks(code)+1))
	open := fence + language + "\n"
	close := "\n" + fence
	if utf8.RuneCountInString(open+close)+8 >= budget {
		open = fence + "\n"
	}
	if utf8.RuneCountInString(open+close)+1 >= budget {
		// A pathological backtick run cannot fit a safe fence; escape literal text.
		return literalParts(rcLiteral.Replace(code), budget, true)
	}
	parts := literalParts(code, budget-utf8.RuneCountInString(open+close), false)
	for i, p := range parts {
		suffix := close
		if strings.HasSuffix(p, "\n") {
			suffix = fence
		}
		parts[i] = open + p + suffix
	}
	return parts
}

// Keep whitespace (especially code indentation) and escape pairs intact.
func literalParts(value string, budget int, escaped bool) []string {
	runes := []rune(value)
	var parts []string
	for len(runes) > 0 {
		cut := min(len(runes), budget)
		if cut < len(runes) {
			for i := cut; i > cut/2; i-- {
				if runes[i-1] == '\n' {
					cut = i
					break
				}
			}
			if escaped {
				slashes := 0
				for i := cut - 1; i >= 0 && runes[i] == '\\'; i-- {
					slashes++
				}
				if slashes%2 == 1 {
					cut--
				}
			}
		}
		if cut < 1 {
			cut = min(2, len(runes))
		}
		parts = append(parts, string(runes[:cut]))
		runes = runes[cut:]
	}
	if len(parts) == 0 {
		return []string{""}
	}
	return parts
}

func packRocketParts(parts []string, separator string, budget int) []string {
	var result []string
	for _, p := range parts {
		if len(result) > 0 && utf8.RuneCountInString(result[len(result)-1]+separator+p) <= budget {
			result[len(result)-1] += separator + p
		} else {
			result = append(result, p)
		}
	}
	return result
}
