package textutil

import (
	"github.com/elliotvegaagent/telegram-mattermost-bridge/internal/model"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestLongRocketCodeKeepsFencesAndIndentation(t *testing.T) {
	e := model.Event{AuthorName: "Alice", Text: "```go\n" + strings.Repeat("    call()\n", 600) + "```"}
	// Each destination message must be independently parseable.
	parts := RocketParts(e, "", nil, 4000)
	for i, p := range parts {
		if utf8.RuneCountInString(p) > 4000 {
			t.Fatal("limit exceeded")
		}
		if strings.Count(p, "```") != 2 {
			t.Fatalf("part %d has broken code fence", i)
		}
		code := strings.Split(p, "```go\n")[1]
		code = strings.Split(code, "```")[0]
		for _, line := range strings.Split(strings.TrimSuffix(code, "\n"), "\n") {
			if line != "    call()" {
				t.Fatalf("code indentation damaged: %q", line)
			}
		}
	}
}

func TestLongRocketInlineFormattingAndQuotesRemainIndependent(t *testing.T) {
	for _, e := range []model.Event{
		{AuthorName: "Alice", Text: "**" + strings.TrimSpace(strings.Repeat("Жирный текст ", 500)) + "**"},
		{AuthorName: "Alice", Text: "> " + strings.Repeat("Цитата ", 900)},
		{AuthorName: "Alice", Text: "`" + strings.Repeat("inline() ", 900) + "`"},
	} {
		parts := RocketParts(e, "", nil, 4000)
		if len(parts) < 2 {
			t.Fatal("test must split")
		}
		for _, p := range parts {
			if utf8.RuneCountInString(p) > 4000 {
				t.Fatal("limit exceeded")
			}
			switch e.Text[0] {
			case '*':
				if strings.Count(p, "*") != 2 {
					t.Fatal("unbalanced bold")
				}
			case '>':
				if !strings.Contains(p, "> ") {
					t.Fatal("quote prefix lost")
				}
			case '`':
				if strings.Count(p, "`") != 2 {
					t.Fatal("unbalanced inline code")
				}
			}
		}
	}
}

func TestOversizedInlineFenceStaysBounded(t *testing.T) {
	fence := strings.Repeat("`", 2501)
	e := model.Event{AuthorName: "Alice", Text: "x " + fence + "a" + strings.Repeat("`", 2500) + "b" + fence}
	parts := RocketParts(e, "", nil, 4000)
	if len(parts) > 10 {
		t.Fatal("pathological code fence amplified output", len(parts))
	}
	for _, p := range parts {
		if utf8.RuneCountInString(p) > 4000 {
			t.Fatal("code fence exceeded hard limit")
		}
	}
}

func FuzzRocketPartsBounded(f *testing.F) {
	for _, seed := range []string{strings.Repeat("**bold** and `code`\n", 500), strings.Repeat("> ", 1500) + "quote", "```go\n" + strings.Repeat("  line()\n", 900) + "```", strings.Repeat("[link](https://example.com/a_b) ", 300)} {
		f.Add(seed)
	}
	f.Fuzz(func(t *testing.T, body string) {
		if len(body) > 32768 {
			t.Skip()
		}
		for _, p := range RocketParts(model.Event{AuthorName: "test", Text: body}, "", nil, 4000) {
			if utf8.RuneCountInString(p) > 4000 {
				t.Fatal("destination length limit exceeded")
			}
		}
	})
}
