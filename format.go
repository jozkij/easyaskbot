package main

import (
	"html"
	"regexp"
	"strings"
)

// Модели отвечают в Markdown, Telegram понимает ограниченный HTML.
// Конвертируем самое частое: ```блоки```, `код`, **жирный**, # заголовки, [ссылки](url), списки "* ".

var (
	reInlineCode = regexp.MustCompile("`([^`\n]+)`")
	reBold       = regexp.MustCompile(`\*\*([^*\n]+)\*\*|__([^_\n]+)__`)
	reHeading    = regexp.MustCompile(`(?m)^#{1,6}\s+(.+)$`)
	reLink       = regexp.MustCompile(`\[([^\]\n]+)\]\((https?://[^)\s]+)\)`)
	reBullet     = regexp.MustCompile(`(?m)^(\s*)[*-]\s+`)
)

func markdownToHTML(md string) string {
	var out strings.Builder
	parts := strings.Split(md, "```")
	for i, p := range parts {
		if i%2 == 1 && i < len(parts)-1 { // блок кода (если закрыт)
			if nl := strings.IndexByte(p, '\n'); nl >= 0 && !strings.ContainsAny(p[:nl], " \t") {
				p = p[nl+1:] // убираем язык после ```
			}
			out.WriteString("<pre>" + html.EscapeString(strings.TrimRight(p, "\n")) + "</pre>")
			continue
		}
		if i%2 == 1 { // незакрытый ``` — оставляем как есть
			out.WriteString(html.EscapeString("```"))
		}
		out.WriteString(formatInline(p))
	}
	return out.String()
}

func formatInline(s string) string {
	var out strings.Builder
	last := 0
	for _, loc := range reInlineCode.FindAllStringSubmatchIndex(s, -1) {
		out.WriteString(formatText(s[last:loc[0]]))
		out.WriteString("<code>" + html.EscapeString(s[loc[2]:loc[3]]) + "</code>")
		last = loc[1]
	}
	out.WriteString(formatText(s[last:]))
	return out.String()
}

func formatText(s string) string {
	s = html.EscapeString(s)
	s = reHeading.ReplaceAllString(s, "<b>$1</b>")
	s = reBold.ReplaceAllString(s, "<b>$1$2</b>")
	s = reLink.ReplaceAllString(s, `<a href="$2">$1</a>`)
	s = reBullet.ReplaceAllString(s, "$1• ")
	return s
}

// splitMessage режет длинный текст по строкам (лимит Telegram — 4096 символов)
// и не разрывает блоки кода: незакрытый ``` закрывается и переоткрывается в следующем куске.
func splitMessage(text string, limit int) []string {
	if len([]rune(text)) <= limit {
		return []string{text}
	}
	var chunks []string
	var cur strings.Builder
	curLen := 0
	flush := func() {
		c := cur.String()
		if strings.Count(c, "```")%2 == 1 {
			c += "\n```"
			chunks = append(chunks, c)
			cur.Reset()
			cur.WriteString("```\n")
			curLen = 4
			return
		}
		if strings.TrimSpace(c) != "" {
			chunks = append(chunks, c)
		}
		cur.Reset()
		curLen = 0
	}
	for _, line := range strings.SplitAfter(text, "\n") {
		r := []rune(line)
		for len(r) > limit { // очень длинная строка без переносов
			if curLen > 0 {
				flush()
			}
			cur.WriteString(string(r[:limit]))
			curLen = limit
			flush()
			r = r[limit:]
		}
		if curLen+len(r) > limit {
			flush()
		}
		cur.WriteString(string(r))
		curLen += len(r)
	}
	if strings.TrimSpace(cur.String()) != "" && cur.String() != "```\n" {
		chunks = append(chunks, cur.String())
	}
	return chunks
}
