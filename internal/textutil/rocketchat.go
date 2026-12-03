package textutil

import (
	"fmt"
	"html"
	"net/url"
	"strings"

	"github.com/yuin/goldmark"
	"github.com/yuin/goldmark/ast"
	"github.com/yuin/goldmark/extension"
	extast "github.com/yuin/goldmark/extension/ast"
	"github.com/yuin/goldmark/text"
	"github.com/yuin/goldmark/util"
)

var rocketMarkdown = goldmark.New(goldmark.WithExtensions(extension.Strikethrough, extension.Table, extension.TaskList))
var rcLiteral = strings.NewReplacer("\\", "\\\\", "*", "\\*", "_", "\\_", "~", "\\~", "`", "\\`", "<", "\\<", ">", "\\>")

// Render the parsed CommonMark structure, rather than replacing delimiters in
// raw text: formatting inside code and escaped literals must remain literal.
func mattermostToRocket(value string) string {
	source := []byte(value)
	root := rocketMarkdown.Parser().Parse(text.NewReader(source))
	return strings.TrimSpace(renderRocketNode(root, source))
}

func renderRocketNode(root ast.Node, source []byte) string {
	var node func(ast.Node) string
	children := func(n ast.Node) string { return "" }
	children = func(n ast.Node) string {
		var b strings.Builder
		for c := n.FirstChild(); c != nil; c = c.NextSibling() {
			b.WriteString(node(c))
		}
		return b.String()
	}
	blocks := func(n ast.Node) string {
		parts := []string{}
		for c := n.FirstChild(); c != nil; c = c.NextSibling() {
			parts = append(parts, strings.TrimRight(node(c), "\n"))
		}
		return strings.Join(parts, "\n\n")
	}
	node = func(n ast.Node) string {
		switch v := n.(type) {
		case *ast.Document:
			return blocks(n)
		case *ast.Paragraph, *ast.TextBlock:
			return children(n)
		case *ast.Text:
			out := rcLiteral.Replace(html.UnescapeString(string(util.UnescapePunctuations(v.Segment.Value(source)))))
			if v.SoftLineBreak() || v.HardLineBreak() {
				out += "\n"
			}
			return out
		case *ast.String:
			return rcLiteral.Replace(string(v.Value))
		case *ast.Emphasis:
			delimiter := "_"
			if v.Level == 2 {
				delimiter = "*"
			}
			return delimiter + children(n) + delimiter
		case *extast.Strikethrough:
			return "~" + children(n) + "~"
		case *ast.CodeSpan:
			var b strings.Builder
			for c := v.FirstChild(); c != nil; c = c.NextSibling() {
				if t, ok := c.(*ast.Text); ok {
					b.Write(t.Segment.Value(source))
				}
			}
			code := strings.ReplaceAll(b.String(), "\n", " ")
			fence := strings.Repeat("`", maxBackticks(code)+1)
			return fence + code + fence
		case *ast.FencedCodeBlock:
			code := strings.TrimSuffix(string(v.Lines().Value(source)), "\n")
			fence := strings.Repeat("`", max(3, maxBackticks(code)+1))
			return fence + string(v.Language(source)) + "\n" + code + "\n" + fence
		case *ast.CodeBlock:
			code := strings.TrimSuffix(string(v.Lines().Value(source)), "\n")
			fence := strings.Repeat("`", max(3, maxBackticks(code)+1))
			return fence + "\n" + code + "\n" + fence
		case *ast.Blockquote:
			return "> " + strings.ReplaceAll(blocks(n), "\n", "\n> ")
		case *ast.Heading:
			return strings.Repeat("#", v.Level) + " " + children(n)
		case *ast.List:
			parts := []string{}
			i := v.Start
			for c := v.FirstChild(); c != nil; c = c.NextSibling() {
				prefix := "- "
				if v.IsOrdered() {
					prefix = fmt.Sprintf("%d. ", i)
					i++
				}
				body := blocks(c)
				parts = append(parts, prefix+strings.ReplaceAll(body, "\n", "\n"+strings.Repeat(" ", len(prefix))))
			}
			return strings.Join(parts, "\n")
		case *extast.TaskCheckBox:
			if v.IsChecked {
				return "[x] "
			}
			return "[ ] "
		case *ast.Link:
			return rocketLink(children(n), string(v.Destination))
		case *ast.Image:
			return rocketLink(children(n), string(v.Destination))
		case *ast.AutoLink:
			destination := string(v.URL(source))
			if v.AutoLinkType == ast.AutoLinkEmail {
				destination = "mailto:" + destination
			}
			return rocketLink(rcLiteral.Replace(string(v.Label(source))), destination)
		case *ast.ThematicBreak:
			return "---"
		case *ast.HTMLBlock:
			return rcLiteral.Replace(string(v.Lines().Value(source)))
		case *ast.RawHTML:
			return rcLiteral.Replace(string(v.Segments.Value(source)))
		case *extast.Table:
			rows := []string{}
			for c := v.FirstChild(); c != nil; c = c.NextSibling() {
				rows = append(rows, node(c))
				if _, ok := c.(*extast.TableHeader); ok {
					rows = append(rows, "|"+strings.Repeat(" --- |", c.ChildCount()))
				}
			}
			return strings.Join(rows, "\n")
		case *extast.TableHeader, *extast.TableRow:
			cells := []string{}
			for c := n.FirstChild(); c != nil; c = c.NextSibling() {
				cells = append(cells, strings.ReplaceAll(node(c), "|", "\\|"))
			}
			return "| " + strings.Join(cells, " | ") + " |"
		default:
			return children(n)
		}
	}
	return mmMention.ReplaceAllString(node(root), "@\u200b$1")
}
func rocketLink(label, destination string) string {
	destination = html.UnescapeString(destination)
	u, err := url.Parse(destination)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https" && u.Scheme != "mailto") {
		return label
	}
	destination = strings.NewReplacer("(", "%28", ")", "%29", "@", "%40", "\n", "", "\r", "").Replace(destination)
	return "[" + label + "](" + destination + ")"
}
func maxBackticks(s string) int {
	longest, run := 0, 0
	for _, r := range s {
		if r == '`' {
			run++
			longest = max(longest, run)
		} else {
			run = 0
		}
	}
	return longest
}

func rocketBlockStart(body string) bool {
	if strings.Contains(body, "\n") {
		return true
	}
	for _, prefix := range []string{"> ", "```", "# ", "## ", "### ", "- ", "1. ", "---", "| "} {
		if strings.HasPrefix(body, prefix) {
			return true
		}
	}
	return false
}
