package gotest

import (
	"regexp"
	"strings"
)

// Patterns that differ between two runs of the same failing test. Left in place
// they make every failure look unique and break "same defect" grouping.
var normalizers = []struct {
	re          *regexp.Regexp
	replacement string
	required    byte // prefilter for patterns without a regexp literal prefix
}{
	{regexp.MustCompile(`\d{4}/\d{2}/\d{2} \d{2}:\d{2}:\d{2}(\.\d+)?`), "<ts>", '/'},
	{regexp.MustCompile(`\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(\.\d+)?Z?`), "<ts>", 'T'},
	{regexp.MustCompile(`/var/folders/[^\s:]+`), "<tmp>", 0},
	{regexp.MustCompile(`/tmp/[^\s:]+`), "<tmp>", 0},
	{regexp.MustCompile(`/private/var/folders/[^\s:]+`), "<tmp>", 0},
	{regexp.MustCompile(`0x[0-9a-fA-F]{6,}`), "<ptr>", 0},
	{regexp.MustCompile(`\b\d+(\.\d+)?(ns|µs|ms|s)\b`), "<dur>", 's'},
	{regexp.MustCompile(`127\.0\.0\.1:\d+`), "<addr>", 0},
	{regexp.MustCompile(`\[::1\]:\d+`), "<addr>", 0},
}

// Normalize collapses run-to-run noise so two failures of the same defect have
// the same normalized text.
func Normalize(s string) string {
	if s == "" {
		return ""
	}
	out := s
	for _, rule := range normalizers {
		if rule.required != 0 && strings.IndexByte(out, rule.required) < 0 {
			continue
		}
		// ReplaceAllString copies the input even when nothing matches.
		matches := rule.re.FindAllStringIndex(out, -1)
		if len(matches) == 0 {
			continue
		}
		var b strings.Builder
		b.Grow(len(out))
		last := 0
		for _, match := range matches {
			b.WriteString(out[last:match[0]])
			b.WriteString(rule.replacement)
			last = match[1]
		}
		b.WriteString(out[last:])
		out = b.String()
	}
	return out
}
