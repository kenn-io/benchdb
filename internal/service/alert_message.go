package service

import (
	"cmp"
	"encoding/json/v2"
	"fmt"
	"math"
	"strconv"
	"strings"

	"go.kenn.io/benchdb/internal/msgfmt"
	"go.kenn.io/benchdb/internal/storage"
)

// alertMessage is what every delivery channel says about an alert event:
// where it happened, what regressed, and how the rest of the run looked.
type alertMessage struct {
	opened     bool
	repository string
	commitSHA  string
	commitURL  string
	subject    string
	rows       []AlertEventRow
	more       int
	counts     string
	reportURL  string
}

func newAlertMessage(event AlertDeliveryEvent) alertMessage {
	var summary AlertEventSummary
	if len(event.Summary) > 0 {
		// An unreadable summary still leaves the repository, commit, and report.
		_ = json.Unmarshal(event.Summary, &summary)
	}
	rows := make([]AlertEventRow, len(summary.Regressed))
	for i, row := range summary.Regressed {
		row.Name = msgfmt.SingleLine(row.Name)
		row.Machine = msgfmt.SingleLine(row.Machine)
		row.Unit = msgfmt.SingleLine(row.Unit)
		row.SeriesURL = msgfmt.SafeHTTPURL(row.SeriesURL)
		rows[i] = row
	}
	m := alertMessage{
		opened:     event.Kind == storage.AlertEventKindOpened,
		repository: msgfmt.SingleLine(shortRepository(event.Repository)),
		subject:    msgfmt.SingleLine(summary.CommitSubject),
		rows:       rows,
		more:       max(cmp.Or(summary.Confirmed, summary.Regressions)-len(rows), 0),
		counts:     alertRunCounts(summary.CIReportSummary),
	}
	if event.CommitSHA != nil && *event.CommitSHA != "" {
		m.commitSHA = msgfmt.SingleLine(*event.CommitSHA)
		if msgfmt.IsHexCommitSHA(m.commitSHA) {
			if spec, err := githubRepositorySpec(event.Repository); err == nil {
				m.commitURL = "https://github.com/" + spec + "/commit/" + m.commitSHA
			}
		}
	}
	m.reportURL = msgfmt.SafeHTTPURL(event.ReportURL)
	return m
}

func (m alertMessage) headline() string {
	switch {
	case m.opened && m.repository == "":
		return "Benchmark regression"
	case m.opened:
		return "Benchmark regression in " + m.repository
	case m.repository == "":
		return "Benchmark regression resolved"
	default:
		return "No longer regressed: " + m.repository
	}
}

// moreText counts the regressed benchmarks the message does not list.
func (m alertMessage) moreText() string {
	switch {
	case len(m.rows) > 0:
		return fmt.Sprintf("and %d more", m.more)
	case m.more == 1:
		return "1 benchmark regressed"
	default:
		return fmt.Sprintf("%d benchmarks regressed", m.more)
	}
}

func (m alertMessage) shortSHA() string {
	return m.commitSHA[:min(len(m.commitSHA), 7)]
}

// plainText is the message without markup, for email and notification text.
func (m alertMessage) plainText() string {
	var b strings.Builder
	b.WriteString(m.headline())
	if m.commitSHA != "" {
		fmt.Fprintf(&b, "\nCommit %s", m.shortSHA())
		if m.subject != "" {
			fmt.Fprintf(&b, ": %s", m.subject)
		}
	}
	for _, row := range m.rows {
		fmt.Fprintf(&b, "\n- %s on %s: %s", row.Name, row.Machine, row.change())
	}
	if m.more > 0 {
		fmt.Fprintf(&b, "\n- %s", m.moreText())
	}
	if m.counts != "" {
		fmt.Fprintf(&b, "\nIn this run: %s", m.counts)
	}
	if m.reportURL != "" {
		fmt.Fprintf(&b, "\nReport: %s", m.reportURL)
	}
	return b.String()
}

// markdown is the message body for GitHub comments and check runs.
func (m alertMessage) markdown() string {
	var b strings.Builder
	if m.commitSHA != "" {
		sha := msgfmt.MarkdownCodeSpan(m.shortSHA())
		if m.commitURL != "" {
			sha = fmt.Sprintf("[%s](%s)", sha, msgfmt.MarkdownLinkURL(m.commitURL))
		}
		fmt.Fprintf(&b, "Commit %s", sha)
		if m.subject != "" {
			fmt.Fprintf(&b, ": %s", msgfmt.MarkdownText(m.subject))
		}
		b.WriteString("\n\n")
	}
	for _, row := range m.rows {
		name := msgfmt.MarkdownCodeSpan(row.Name)
		if row.SeriesURL != "" {
			name = fmt.Sprintf("[%s](%s)", name, msgfmt.MarkdownLinkURL(row.SeriesURL))
		}
		fmt.Fprintf(&b, "- %s on %s: %s\n", name, msgfmt.MarkdownText(row.Machine), row.markdownChange())
	}
	if m.more > 0 {
		fmt.Fprintf(&b, "- %s\n", m.moreText())
	}
	if len(m.rows) > 0 || m.more > 0 {
		b.WriteString("\n")
	}
	if m.counts != "" {
		fmt.Fprintf(&b, "In this run: %s\n\n", m.counts)
	}
	if m.reportURL != "" {
		fmt.Fprintf(&b, "[Open BenchDB report](%s)\n", msgfmt.MarkdownLinkURL(m.reportURL))
	}
	return strings.TrimRight(b.String(), "\n")
}

func (m alertMessage) slack() slackMessage {
	icon := ":white_check_mark:"
	if m.opened {
		icon = ":small_red_triangle_down:"
	}
	header := fmt.Sprintf("%s *%s*", icon, slackEscape(truncateRunes(m.headline(), slackFieldLimit)))
	if m.commitSHA != "" {
		var sha string
		switch {
		case m.commitURL != "":
			sha = fmt.Sprintf("<%s|%s>", m.commitURL, m.shortSHA())
		case msgfmt.IsHexCommitSHA(m.commitSHA):
			sha = "`" + m.shortSHA() + "`"
		default:
			sha = slackEscape(m.shortSHA())
		}
		header += "\nCommit " + sha
		if m.subject != "" {
			header += ": " + slackEscape(truncateRunes(m.subject, slackFieldLimit))
		}
	}
	message := slackMessage{Text: slackFallbackText(m), Blocks: []slackBlock{slackSection(header)}}
	lines := make([]string, 0, len(m.rows)+1)
	for _, row := range m.rows {
		name := slackEscape(truncateRunes(row.Name, slackFieldLimit))
		if u := slackLinkURL(row.SeriesURL); u != "" {
			name = fmt.Sprintf("<%s|%s>", u, name)
		}
		machine := slackEscape(truncateRunes(row.Machine, slackFieldLimit))
		lines = append(lines, fmt.Sprintf("• %s on %s: %s", name, machine, slackEscape(row.change())))
	}
	if m.more > 0 {
		lines = append(lines, "• "+m.moreText())
	}
	message.Blocks = append(message.Blocks, slackSections(lines)...)
	var footer []string
	if m.counts != "" {
		footer = append(footer, "In this run: "+m.counts)
	}
	if u := slackLinkURL(m.reportURL); u != "" {
		footer = append(footer, fmt.Sprintf("<%s|Open report>", u))
	}
	if len(footer) > 0 {
		message.Blocks = append(message.Blocks, slackSection(strings.Join(footer, "  ·  ")))
	}
	return message
}

// slackFallbackText is what Slack shows in notifications, where blocks do
// not render.
func slackFallbackText(m alertMessage) string {
	text := truncateRunes(m.headline(), slackFieldLimit)
	if m.commitSHA != "" {
		text += " at " + m.shortSHA()
	}
	if len(m.rows) > 0 {
		text += fmt.Sprintf(": %s %s", truncateRunes(m.rows[0].Name, slackFieldLimit), signedPercent(m.rows[0].PercentChange))
		if extra := len(m.rows) - 1 + m.more; extra > 0 {
			text += fmt.Sprintf(" and %d more", extra)
		}
	}
	return slackEscape(text)
}

// Slack rejects a section whose text exceeds 3000 characters. Display fields
// are cut short enough that one escaped row line always fits.
const (
	slackSectionLimit = 3000
	slackFieldLimit   = 120
)

// slackSections packs lines into as few sections as Slack's limit allows.
func slackSections(lines []string) []slackBlock {
	var blocks []slackBlock
	var current strings.Builder
	for _, line := range lines {
		if current.Len() > 0 && current.Len()+1+len(line) > slackSectionLimit {
			blocks = append(blocks, slackSection(current.String()))
			current.Reset()
		}
		if current.Len() > 0 {
			current.WriteString("\n")
		}
		current.WriteString(line)
	}
	if current.Len() > 0 {
		blocks = append(blocks, slackSection(current.String()))
	}
	return blocks
}

func truncateRunes(text string, limit int) string {
	runes := []rune(text)
	if len(runes) <= limit {
		return text
	}
	return string(runes[:limit-1]) + "…"
}

func slackSection(text string) slackBlock {
	return slackBlock{Type: "section", Text: slackTextBlock{Type: "mrkdwn", Text: text, Verbatim: true}}
}

func slackEscape(text string) string {
	return strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;").Replace(msgfmt.SingleLine(text))
}

func slackLinkURL(raw string) string {
	safe := msgfmt.SafeHTTPURL(raw)
	if safe == "" || strings.ContainsAny(safe, "<>|") {
		return ""
	}
	return safe
}

// change reads like "1.53 GB/s → 1.47 GB/s (−3.6% vs recent runs)".
func (row AlertEventRow) change() string {
	return fmt.Sprintf("%s → %s (%s vs recent runs)",
		formatAlertValue(row.Before, row.Unit), formatAlertValue(row.After, row.Unit),
		signedPercent(row.PercentChange))
}

func (row AlertEventRow) markdownChange() string {
	unit := row.Unit
	if unit != "s" && unit != "B/s" {
		unit = msgfmt.MarkdownText(unit)
	}
	return fmt.Sprintf("%s → %s (%s vs recent runs)",
		formatAlertValue(row.Before, unit), formatAlertValue(row.After, unit),
		signedPercent(row.PercentChange))
}

func signedPercent(value float64) string {
	sign := "+"
	if value < 0 {
		sign = "−"
	}
	return sign + strconv.FormatFloat(math.Abs(value), 'f', 1, 64) + "%"
}

type alertScale struct {
	factor float64
	unit   string
}

// alertScales are the readable forms of a unit, the largest first.
var alertScales = map[string][]alertScale{
	"s":   {{1, "s"}, {1e-3, "ms"}, {1e-6, "µs"}, {1e-9, "ns"}},
	"ns":  {{1e9, "s"}, {1e6, "ms"}, {1e3, "µs"}, {1, "ns"}},
	"B":   {{1e12, "TB"}, {1e9, "GB"}, {1e6, "MB"}, {1e3, "kB"}, {1, "B"}},
	"B/s": {{1e12, "TB/s"}, {1e9, "GB/s"}, {1e6, "MB/s"}, {1e3, "kB/s"}, {1, "B/s"}},
}

// formatAlertValue writes times, bytes, and byte rates in a readable unit with
// three significant digits, and other values in their own unit with four.
func formatAlertValue(value float64, unit string) string {
	digits := 4
	if scales := alertScales[unit]; scales != nil && value != 0 {
		digits = 3
		scale := scales[len(scales)-1]
		for _, larger := range scales {
			if math.Abs(value) >= 0.9995*larger.factor { // what rounds up to 1
				scale = larger
				break
			}
		}
		value, unit = value/scale.factor, scale.unit
	}
	formatted := formatSignificant(value, digits)
	if unit == "" {
		return formatted
	}
	return formatted + " " + unit
}

// formatSignificant rounds value to a number of significant digits, but never
// its whole part, and writes it without an exponent: 1234567.8 is 1,234,568.
func formatSignificant(value float64, digits int) string {
	size := math.Floor(math.Log10(math.Abs(value)))
	if value == 0 || math.IsInf(value, 0) || math.IsNaN(value) || size < -12 || size > 15 {
		return strconv.FormatFloat(value, 'g', digits, 64)
	}
	text := strconv.FormatFloat(value, 'f', max(digits-1-int(size), 0), 64)
	whole, fraction, _ := strings.Cut(text, ".")
	for i := len(whole) - 3; i > 0 && whole[i-1] != '-'; i -= 3 {
		whole = whole[:i] + "," + whole[i:]
	}
	if fraction = strings.TrimRight(fraction, "0"); fraction != "" {
		return whole + "." + fraction
	}
	return whole
}

// alertRunCounts describes the run. Compared rows include those without
// enough history to judge, so only analyzed rows count as unchanged.
func alertRunCounts(summary CIReportSummary) string {
	if summary.Compared == 0 {
		return ""
	}
	unchanged := max(summary.Analyzed-summary.Regressions-summary.Improvements, 0)
	counts := fmt.Sprintf("%d regressed, %d improved, %d unchanged", summary.Regressions, summary.Improvements, unchanged)
	if unjudged := summary.Compared - summary.Analyzed; unjudged > 0 {
		counts += fmt.Sprintf(", %d without enough history", unjudged)
	}
	return counts
}

// shortRepository names a GitHub repository as owner/name and leaves other
// repository URLs whole.
func shortRepository(repository string) string {
	if spec, err := githubRepositorySpec(repository); err == nil {
		return spec
	}
	return repository
}
