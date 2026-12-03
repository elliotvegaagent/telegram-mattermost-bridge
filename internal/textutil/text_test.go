package textutil

import (
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/elliotvegaagent/telegram-mattermost-bridge/internal/model"
)

func TestRenderUsesCompactAuthorFormat(t *testing.T) {
	mm := model.Event{Platform: model.Mattermost, Kind: model.Message, AuthorName: "Иван Петров", Text: "все понятно"}
	if got := Render(mm, model.Telegram, "", true); got != "Иван Петров: все понятно" {
		t.Fatalf("unexpected Telegram text: %q", got)
	}
	tg := model.Event{Platform: model.Telegram, Kind: model.Message, AuthorName: "Антон", Text: "Спасибо"}
	if got := Render(tg, model.Mattermost, "", true); got != "*Антон:* Спасибо" {
		t.Fatalf("unexpected Mattermost text: %q", got)
	}
}

func TestRenderNeutralizesMattermostMentionsAndMarkdown(t *testing.T) {
	event := model.Event{Platform: model.Telegram, Kind: model.Message, AuthorName: "Ан*тон @all", Text: "@channel @here @пользователь *важно*"}
	got := Render(event, model.Mattermost, "", true)
	for _, mention := range []string{"@all", "@channel", "@here", "@пользователь"} {
		if strings.Contains(got, mention) {
			t.Fatalf("mention was not neutralized: %q", got)
		}
	}
	if !strings.HasPrefix(got, "*Ан\\*тон @\u200ball:* ") {
		t.Fatalf("author was not safely italicized: %q", got)
	}
	if !strings.Contains(got, "\\*важно\\*") {
		t.Fatalf("markdown was not escaped: %q", got)
	}
}

func TestSplitRespectsRuneLimit(t *testing.T) {
	parts := Split(strings.Repeat("я", 80), 30)
	if len(parts) < 2 {
		t.Fatal("expected multiple parts")
	}
	for _, part := range parts {
		if utf8.RuneCountInString(part) > 30 {
			t.Fatalf("part exceeds limit: %q", part)
		}
	}
}

func TestSafeFilename(t *testing.T) {
	if got := SafeFilename("../bad\nname.txt"); got != ".._bad name.txt" {
		t.Fatalf("unexpected name %q", got)
	}
}

func TestRocketChatMarkdownDialect(t *testing.T) {
	cases := []struct{ source, want string }{
		{"**bold?**", "_Alice:_ *bold?*"},
		{"*italic* and ~~old~~", "_Alice:_ _italic_ and ~old~"},
		{"`codeblock?`", "_Alice:_ `codeblock?`"},
		{"> quote\n> **bold**", "_Alice:_\n\n> quote\n> *bold*"},
		{"```go\nx := \"**literal**\"\n```", "_Alice:_\n\n```go\nx := \"**literal**\"\n```"},
		{"- **one**\n- two", "_Alice:_\n\n- *one*\n- two"},
	}
	for _, c := range cases {
		t.Run(c.source, func(t *testing.T) {
			e := model.Event{Platform: model.Mattermost, Kind: model.Message, AuthorName: "Alice", Text: c.source}
			if got := Render(e, model.RocketChat, "", true); got != c.want {
				t.Fatalf("got %q; want %q", got, c.want)
			}
		})
	}
}

func TestRocketChatMarkdownKeepsCodeLiteralAndMentionsInert(t *testing.T) {
	e := model.Event{Platform: model.Mattermost, Kind: model.Message, AuthorName: "A_* @all", Text: "**bold @here** and `**literal**`\n\n[link](https://example.com/a)\n\n> @channel quote"}
	got := Render(e, model.RocketChat, "", true)
	for _, name := range []string{"@all", "@here", "@channel"} {
		if strings.Contains(got, name) {
			t.Fatalf("active mention %s", name)
		}
	}
	for _, want := range []string{"*bold @\u200bhere*", "`**literal**`", "[link](https://example.com/a)", "> @\u200bchannel quote"} {
		if !strings.Contains(got, want) {
			t.Fatalf("missing %q in %q", want, got)
		}
	}
	e.Text = "\\*literal\\* and [unsafe](javascript:alert(1))"
	got = Render(e, model.RocketChat, "", true)
	if strings.Contains(got, "javascript:") || !strings.Contains(got, "\\*literal\\*") {
		t.Fatal(got)
	}
}
