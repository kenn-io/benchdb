package msgfmt

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestSingleLineReplacesLineBreaksAndControlCharacters(t *testing.T) {
	assert.Equal(t, "a b c d e f g", SingleLine("a\r\nb\nc\rd\u2028e\u2029f\x00g"))
	assert.Equal(t, "plain text 1.53 GB/s", SingleLine("plain text 1.53 GB/s"))
	assert.Equal(t, "esc [31mred", SingleLine("esc\x1b[31mred"))
}

func TestIsHexCommitSHA(t *testing.T) {
	assert.True(t, IsHexCommitSHA("abcdef0"))
	assert.True(t, IsHexCommitSHA("c71cab86fef397b63d67596695200230af404c7c"))
	assert.True(t, IsHexCommitSHA("ABCDEF0123456789"))
	assert.False(t, IsHexCommitSHA("abc123"))
	assert.False(t, IsHexCommitSHA("sha-1"))
	assert.False(t, IsHexCommitSHA("x> <!channel> <https://evil.example/a"))
	assert.False(t, IsHexCommitSHA("c71cab86\nfake"))
}

func TestMarkdownCodeSpanFencesBackticksAndSanitizesNewlines(t *testing.T) {
	assert.Equal(t, "`tpch`", MarkdownCodeSpan("tpch"))
	assert.Equal(t, "``a`b``", MarkdownCodeSpan("a`b"))
	assert.Equal(t, "``` ``a`` ```", MarkdownCodeSpan("``a``"))
	assert.Equal(t, "`` `leading ``", MarkdownCodeSpan("`leading"))
	assert.Equal(t, "`` trailing` ``", MarkdownCodeSpan("trailing`"))
	assert.Equal(t, "`padded`", MarkdownCodeSpan("padded"))
	assert.Equal(t, "`  padded  `", MarkdownCodeSpan(" padded "))
	assert.Equal(t, "``a` [click](https://evil.example) ## Fake``",
		MarkdownCodeSpan("a` [click](https://evil.example)\n## Fake"))
}

func TestMarkdownTableCodeSpanEscapesPipes(t *testing.T) {
	assert.Equal(t, "`plain`", MarkdownTableCodeSpan("plain"))
	assert.Equal(t, "`a`&#124;`b`", MarkdownTableCodeSpan("a|b"))
	assert.Equal(t, "`` a` ``&#124;`b next`", MarkdownTableCodeSpan("a`|b\nnext"))
	assert.Equal(t, "&#124;`lead`", MarkdownTableCodeSpan("|lead"))
	assert.Equal(t, "`trail`&#124;", MarkdownTableCodeSpan("trail|"))
	assert.Equal(t, "`a`&#124;&#124;`b`", MarkdownTableCodeSpan("a||b"))

	for _, name := range []string{
		`a\|[click](https://evil.example)`,
		`a\\|[click](https://evil.example)`,
		`a\\\|[click](https://evil.example)`,
		"a`|b|c",
	} {
		cell := MarkdownTableCodeSpan(name)
		assert.NotContains(t, cell, "|", "cell for %q must contain no raw pipe", name)
		row := "| regressed | " + cell + " | `-` | 1 | 2 |"
		assert.Equal(t, 6, strings.Count(row, "|"), "rendered table row must keep 5 columns for %q: %s", name, row)
	}
}

func TestMarkdownTextNeutralizesLinksMentionsHTMLAndAutolinks(t *testing.T) {
	got := MarkdownText("[Approve](https://evil.example) ![img](http://evil.example/x) www.evil.example @org/team <img src=x>\n## Fake")
	assert.NotContains(t, got, "\n")
	assert.NotContains(t, got, "[Approve](")
	assert.NotContains(t, got, "https://")
	assert.NotContains(t, got, "http://")
	assert.NotContains(t, got, "www.")
	assert.NotContains(t, got, "@org")
	assert.NotContains(t, got, "<img")
	assert.Contains(t, got, "@\u200borg/team")
	assert.Contains(t, got, `https\://evil.example`)
	assert.Contains(t, got, `www\.evil.example`)

	assert.Equal(t, "Benchmark regression in org/repo", MarkdownText("Benchmark regression in org/repo"))
	assert.Equal(t, "box-a", MarkdownText("box-a"))
	assert.Equal(t, "1.53 GB/s", MarkdownText("1.53 GB/s"))
}

func TestMarkdownLinkURLNeutralizesDelimiters(t *testing.T) {
	assert.Equal(t,
		"https://benchdb.example/compare?baseline=a&contender=b",
		MarkdownLinkURL("https://benchdb.example/compare?baseline=a&contender=b"),
	)
	assert.Equal(t,
		"https://benchdb.example/runs/a%29%20%3Cx%3E",
		MarkdownLinkURL("https://benchdb.example/runs/a) <x>"),
	)
}
