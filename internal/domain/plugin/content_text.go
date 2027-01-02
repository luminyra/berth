package plugin

import (
	"fmt"
	"regexp"
	"slices"
	"strings"
	"unicode"
)

// CheckListing checks the texts of a submission beside its files, by field.
func CheckListing(fields ...[2]string) []Finding {
	var found []Finding
	for _, f := range fields {
		for _, x := range checkText("", f[1]) {
			x.Detail = f[0] + ": " + x.Detail
			found = append(found, x)
		}
	}
	return found
}

// checkText looks for text that does not show and for secrets.
func checkText(name, text string) []Finding {
	var found []Finding
	if name != "" {
		text = strings.TrimPrefix(text, "\uFEFF") // of a file, where editors put one
	}
	if at := hiddenText(text); at != nil {
		found = append(found, Finding{Code: FindingHidden, Path: name, Detail: strings.Join(at, ", ")})
	}
	for _, s := range secrets {
		if !slices.ContainsFunc(s.parts, func(p string) bool { return strings.Contains(text, p) }) {
			continue // far quicker than the pattern
		}
		if loc := s.pattern.FindStringIndex(text); loc != nil {
			found = append(found, Finding{Code: FindingSecret, Path: name, Detail: fmt.Sprintf("line %d: %s", 1+strings.Count(text[:loc[0]], "\n"), s.name)})
		}
	}
	return found
}

// secrets are the formats of well-known keys, each with the parts of which a
// key has one. A finding never repeats a key.
var secrets = []struct {
	name    string
	parts   []string
	pattern *regexp.Regexp
}{
	{"a private key", []string{"PRIVATE KEY", "AGE-SECRET-KEY-"}, regexp.MustCompile(`-----BEGIN [A-Z0-9 ]*PRIVATE KEY( BLOCK)?-----|AGE-SECRET-KEY-1[0-9A-Z]{20,}`)},
	{"an AWS access key", []string{"AKIA", "ASIA"}, regexp.MustCompile(`\b(AKIA|ASIA)[0-9A-Z]{16}\b`)},
	{"an Alibaba Cloud access key", []string{"LTAI"}, regexp.MustCompile(`\bLTAI[0-9A-Za-z]{12,26}\b`)},
	{"a Tencent Cloud secret ID", []string{"AKID"}, regexp.MustCompile(`\bAKID[0-9A-Za-z]{32}\b`)},
	{"a GitHub token", []string{"ghp_", "gho_", "ghu_", "ghs_", "ghr_", "github_pat_"}, regexp.MustCompile(`\b(gh[pousr]_[0-9A-Za-z]{36,}|github_pat_[0-9A-Za-z_]{50,})`)},
	{"a GitLab token", []string{"glpat-"}, regexp.MustCompile(`\bglpat-[0-9A-Za-z_-]{20,}`)},
	{"a Slack token", []string{"xox", "hooks.slack.com"}, regexp.MustCompile(`\bxox[abeoprs]-[0-9A-Za-z-]{10,}|hooks\.slack\.com/services/T[0-9A-Z]+/B[0-9A-Z]+/[0-9A-Za-z]{20,}`)},
	{"a Stripe key", []string{"k_live_", "k_test_"}, regexp.MustCompile(`\b(sk|rk)_(live|test)_[0-9A-Za-z]{20,}`)},
	{"an API key of an AI provider", []string{"sk-"}, regexp.MustCompile(`\bsk-((ant|proj|svcacct|admin|or)-[0-9A-Za-z_-]{20,}|[0-9A-Za-z]{32,})`)},
	{"a Google API key", []string{"AIza"}, regexp.MustCompile(`\bAIza[0-9A-Za-z_-]{35}`)},
	{"a Hugging Face token", []string{"hf_"}, regexp.MustCompile(`\bhf_[0-9A-Za-z]{30,}`)},
	{"an npm token", []string{"npm_"}, regexp.MustCompile(`\bnpm_[0-9A-Za-z]{36}`)},
	{"a PyPI token", []string{"pypi-"}, regexp.MustCompile(`\bpypi-AgEI[0-9A-Za-z_-]{40,}`)},
	{"a SendGrid key", []string{"SG."}, regexp.MustCompile(`\bSG\.[0-9A-Za-z_-]{20,}\.[0-9A-Za-z_-]{40,}`)},
	{"a Telegram bot token", []string{":AA"}, regexp.MustCompile(`\b[0-9]{8,10}:AA[0-9A-Za-z_-]{33}\b`)},
	{"a webhook secret", []string{"whsec_"}, regexp.MustCompile(`\bwhsec_[0-9A-Za-z+/=]{24,}`)},
}

// Scripts whose writing needs characters that do not show.
var (
	joined = []*unicode.RangeTable{
		unicode.Arabic, unicode.Syriac, unicode.Nko, unicode.Mandaic, unicode.Mongolian, unicode.Adlam,
		unicode.Devanagari, unicode.Bengali, unicode.Gurmukhi, unicode.Gujarati, unicode.Oriya, unicode.Tamil,
		unicode.Telugu, unicode.Kannada, unicode.Malayalam, unicode.Sinhala, unicode.Khmer, unicode.Myanmar, unicode.Tibetan,
	}
	rightToLeft = []*unicode.RangeTable{unicode.Arabic, unicode.Hebrew, unicode.Syriac, unicode.Thaana, unicode.Nko, unicode.Mandaic, unicode.Adlam}
	// These write no spaces between words, and mark where a line may break.
	unspaced = []*unicode.RangeTable{unicode.Thai, unicode.Lao, unicode.Khmer, unicode.Myanmar, unicode.Tibetan, unicode.Javanese, unicode.Balinese}
)

// hiddenText lists where text has characters that do not show or that change
// its order, such as "line 3: U+202E", or nothing. Those that the script
// around them or an emoji needs are fine.
func hiddenText(text string) []string {
	var at []string
	n := 0
	for line := range strings.SplitSeq(text, "\n") {
		n++
		rtl := strings.ContainsAny(line, "\u200e\u200f\u061c") &&
			strings.ContainsFunc(line, func(r rune) bool { return unicode.In(r, rightToLeft...) })
		runes := []rune(line)
		for i, r := range runes {
			if !invisible(r) || needed(runes, i, rtl) {
				continue
			}
			if len(at) == maxDetailsPerCheck {
				return append(at, "and more")
			}
			at = append(at, fmt.Sprintf("line %d: U+%04X", n, r))
		}
	}
	return at
}

func invisible(r rune) bool {
	switch {
	case r == '\t' || r == '\r' || r == '\f':
		return false
	case r < 0x7f:
		return r < ' '
	case unicode.Is(unicode.Prepended_Concatenation_Mark, r):
		return false // visible, though Unicode calls them format characters
	}
	return unicode.In(r, unicode.Cc, unicode.Cf, misleading, unicode.Variation_Selector, unicode.Other_Default_Ignorable_Code_Point)
}

// needed reports whether the writing around an invisible character needs it.
// rtl says whether its line has a script that runs from right to left.
func needed(line []rune, i int, rtl bool) bool {
	var prev, next rune
	if i > 0 {
		prev = line[i-1]
	}
	if i+1 < len(line) {
		next = line[i+1]
	}
	r := line[i]
	switch {
	case unicode.Is(misleading, r):
		return false
	case r == 0x200c: // zero width non-joiner
		return unicode.In(prev, joined...)
	case r == 0x200d: // zero width joiner
		return unicode.In(prev, joined...) || pictorial(prev) && pictorial(next)
	case r == 0x200e || r == 0x200f || r == 0x061c: // marks of direction
		return rtl
	case r == 0x200b: // zero width space
		return unicode.In(prev, unspaced...) || unicode.In(next, unspaced...)
	case r >= 0x180b && r <= 0x180f: // selectors and the vowel separator of Mongolian
		return unicode.Is(unicode.Mongolian, prev)
	case r == 0xfe0e || r == 0xfe0f: // text or emoji style
		return pictorial(prev) && prev != r || prev == 0x2139 || prev == 0x3030 || prev == '#' || prev == '*' || prev >= '0' && prev <= '9'
	case r >= 0xfe00 && r <= 0xfe0d:
		return unicode.In(prev, unicode.Han, unicode.Sm, unicode.Myanmar)
	case unicode.Is(unicode.Variation_Selector, r):
		return unicode.Is(unicode.Han, prev)
	}
	return false
}

// pictorial reports whether r is a symbol that emoji are made of, or the
// style after one.
func pictorial(r rune) bool {
	return r == 0xfe0f || r > 0x7f && unicode.In(r, unicode.So, unicode.Sk, unicode.Sm, unicode.Po)
}
