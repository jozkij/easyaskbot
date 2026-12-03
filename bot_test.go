package main

import (
	"strings"
	"testing"
)

func TestMarkdownToHTML(t *testing.T) {
	cases := map[string]string{
		"**жирный** и `a<b`":             "<b>жирный</b> и <code>a&lt;b</code>",
		"# Заголовок":                    "<b>Заголовок</b>",
		"* пункт\n- ещё":                 "• пункт\n• ещё",
		"[сайт](https://x.io/a)":         `<a href="https://x.io/a">сайт</a>`,
		"```go\nfmt.Println(\"<\")\n```": "<pre>fmt.Println(&#34;&lt;&#34;)</pre>",
		"незакрытый ``` блок":            "незакрытый ``` блок",
		"`**не жирный**`":                "<code>**не жирный**</code>",
	}
	for in, want := range cases {
		if got := markdownToHTML(in); got != want {
			t.Errorf("markdownToHTML(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestSplitMessage(t *testing.T) {
	long := strings.Repeat("строка текста\n", 500)
	chunks := splitMessage(long, 1000)
	if len(chunks) < 2 {
		t.Fatalf("expected several chunks, got %d", len(chunks))
	}
	for _, c := range chunks {
		if n := len([]rune(c)); n > 1000 {
			t.Errorf("chunk too long: %d", n)
		}
	}
	code := "```\n" + strings.Repeat("x := 1\n", 300) + "```"
	for _, c := range splitMessage(code, 500) {
		if strings.Count(c, "```")%2 != 0 {
			t.Errorf("unbalanced code fence in chunk: %q", c[:20])
		}
	}
}

func TestParseCommandAndMention(t *testing.T) {
	b := &Bot{me: &User{Username: "MyAiBot"}}
	if cmd, args, ok := b.parseCommand("/ask@myaibot как дела"); !ok || cmd != "ask" || args != "как дела" {
		t.Errorf("got %q %q %v", cmd, args, ok)
	}
	if _, _, ok := b.parseCommand("/start@OtherBot"); ok {
		t.Error("command for another bot must be ignored")
	}
	if got := removeMention("@MyAiBot, что это?", "MyAiBot"); got != "что это?" {
		t.Errorf("removeMention = %q", got)
	}
}
