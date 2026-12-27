// Package msgfmt escapes untrusted submitted values for single-line plain text,
// GitHub Flavored Markdown, and Slack mrkdwn notifications.
package msgfmt

import (
	"net/url"
	"strings"
	"unicode"
	"unicode/utf8"
)

// SingleLine replaces line breaks, Unicode line/paragraph separators, and
// control characters with ASCII spaces so submitted values cannot forge lines
// or emit terminal/email control sequences.
func SingleLine(value string) string {
	var b strings.Builder
	b.Grow(len(value))
	for i := 0; i < len(value); {
		if value[i] == '\r' && i+1 < len(value) && value[i+1] == '\n' {
			b.WriteByte(' ')
			i += 2
			continue
		}
		if value[i] < 0x80 {
			c := value[i]
			if c < 0x20 || c == 0x7f {
				b.WriteByte(' ')
			} else {
				b.WriteByte(c)
			}
			i++
			continue
		}
		r, size := utf8.DecodeRuneInString(value[i:])
		if r == '\u2028' || r == '\u2029' || unicode.IsControl(r) {
			b.WriteByte(' ')
		} else {
			b.WriteString(value[i : i+size])
		}
		i += size
	}
	return b.String()
}

// IsHexCommitSHA reports whether value is a 7-to-64-character hexadecimal git
// commit SHA safe to embed in a commit link.
func IsHexCommitSHA(value string) bool {
	if len(value) < 7 || len(value) > 64 {
		return false
	}
	for i := range len(value) {
		c := value[i]
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') && (c < 'A' || c > 'F') {
			return false
		}
	}
	return true
}

// MarkdownCodeSpan renders value as a single-line CommonMark code span using a
// backtick fence longer than any contiguous backtick run in value.
func MarkdownCodeSpan(value string) string {
	clean := SingleLine(value)
	maxRun := 0
	current := 0
	for i := range len(clean) {
		if clean[i] == '`' {
			current++
			if current > maxRun {
				maxRun = current
			}
		} else {
			current = 0
		}
	}
	fence := strings.Repeat("`", maxRun+1)
	needsPad := len(clean) > 0 && (clean[0] == '`' || clean[len(clean)-1] == '`' ||
		(clean[0] == ' ' && clean[len(clean)-1] == ' ' && strings.Trim(clean, " ") != ""))
	if needsPad {
		return fence + " " + clean + " " + fence
	}
	return fence + clean + fence
}

// MarkdownTableCodeSpan renders value as a single-line code span safe inside a
// GitHub Flavored Markdown table cell. When value contains pipe characters, it
// splits around them and joins the code-span segments with the HTML character
// reference &#124; so no literal pipe appears in the cell (avoiding GFM parser
// disagreements when backslashes precede a pipe).
func MarkdownTableCodeSpan(value string) string {
	clean := SingleLine(value)
	if !strings.ContainsRune(clean, '|') {
		return MarkdownCodeSpan(clean)
	}
	parts := strings.Split(clean, "|")
	var b strings.Builder
	for i, part := range parts {
		if i > 0 {
			b.WriteString("&#124;")
		}
		if part != "" {
			b.WriteString(MarkdownCodeSpan(part))
		}
	}
	return b.String()
}

// MarkdownText renders value as literal single-line GitHub Flavored Markdown
// text: control characters and newlines become spaces, Markdown and HTML
// delimiters are backslash-escaped, @mentions are broken with a zero-width
// space, and bare URL autolinks (:// and www.) are neutralized.
func MarkdownText(value string) string {
	clean := SingleLine(value)
	var b strings.Builder
	b.Grow(len(clean))
	for i := 0; i < len(clean); i++ {
		c := clean[i]
		switch c {
		case '<':
			b.WriteString("&lt;")
		case '>':
			b.WriteString("&gt;")
		case '\\', '`', '*', '_', '[', ']', '(', ')', '!', '#', '|', '~':
			b.WriteByte('\\')
			b.WriteByte(c)
		case '@':
			b.WriteString("@\u200b")
		case ':':
			if strings.HasPrefix(clean[i:], "://") {
				b.WriteString(`\:`)
			} else {
				b.WriteByte(c)
			}
		case '.':
			if i >= 3 && strings.EqualFold(clean[i-3:i], "www") &&
				(i == 3 || !isASCIIAlphaNum(clean[i-4])) {
				b.WriteString(`\.`)
			} else {
				b.WriteByte(c)
			}
		default:
			b.WriteByte(c)
		}
	}
	return b.String()
}

func isASCIIAlphaNum(c byte) bool {
	return (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9')
}

// MarkdownLinkURL sanitizes a URL before embedding it inside a Markdown
// [label](url) destination so parentheses, angle brackets, or whitespace cannot
// close the link early.
func MarkdownLinkURL(raw string) string {
	clean := strings.TrimSpace(SingleLine(raw))
	return strings.NewReplacer(
		" ", "%20",
		"(", "%28",
		")", "%29",
		"<", "%3C",
		">", "%3E",
	).Replace(clean)
}

// SafeHTTPURL returns raw when it is an absolute http or https URL with a
// non-empty host and no control characters, and "" otherwise.
func SafeHTTPURL(raw string) string {
	if raw == "" {
		return ""
	}
	for _, r := range raw {
		if r == '\u2028' || r == '\u2029' || unicode.IsControl(r) || unicode.IsSpace(r) {
			return ""
		}
	}
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return ""
	}
	return raw
}
