// Package slug implements Home Assistant's slugify (homeassistant.util.slugify):
// python-slugify's legacy pipeline with text-unidecode transliteration. It
// is used for entity ids, so it must match Home Assistant exactly.
package slug

import (
	_ "embed"
	"html"
	"regexp"
	"strconv"
	"strings"

	"golang.org/x/text/unicode/norm"
)

// data.bin is text_unidecode's table: NUL-separated ASCII replacements,
// indexed by code point - 1. See unidecode/LICENSE.
//
//go:embed unidecode/data.bin
var tableData string

var table = strings.Split(tableData, "\x00")

// Transliterate returns text_unidecode's ASCII replacement for r ("" for
// code points beyond the table).
func Transliterate(r rune) string {
	if r == 0 {
		return "\x00"
	}
	if int(r)-1 < len(table) {
		return table[r-1]
	}
	return ""
}

var (
	slugEntityRe   = regexp.MustCompile(`&([A-Za-z][A-Za-z0-9]*);`)
	slugDecimalRe  = regexp.MustCompile(`&#(\d+);`)
	slugHexRe      = regexp.MustCompile(`&#x([\da-fA-F]+);`)
	slugQuoteRe    = regexp.MustCompile(`'+`)
	slugDisallowed = regexp.MustCompile(`[^-a-zA-Z0-9]+`)
	slugDupDash    = regexp.MustCompile(`-{2,}`)
)

// Slugify is homeassistant.util.slugify: python-slugify's legacy pipeline
// with text-unidecode transliteration, returning "unknown" for an empty
// slug of non-empty input.
func Slugify(text, separator string) string {
	if text == "" {
		return ""
	}
	s := slugQuoteRe.ReplaceAllString(text, "-")
	s = transliterate(norm.NFKD.String(s))
	s = slugEntityRe.ReplaceAllStringFunc(s, func(m string) string {
		if u := html.UnescapeString(m); u != m && len([]rune(u)) == 1 {
			return u
		}
		return m
	})
	s = slugDecimalRe.ReplaceAllStringFunc(s, func(m string) string {
		n, err := strconv.ParseInt(m[2:len(m)-1], 10, 32)
		if err != nil || n > 0x10ffff || (n >= 0xd800 && n <= 0xdfff) {
			return m
		}
		return string(rune(n))
	})
	s = slugHexRe.ReplaceAllStringFunc(s, func(m string) string {
		n, err := strconv.ParseInt(m[3:len(m)-1], 16, 32)
		if err != nil || n > 0x10ffff || (n >= 0xd800 && n <= 0xdfff) {
			return m
		}
		return string(rune(n))
	})
	s = strings.ToLower(norm.NFKD.String(s))
	s = slugQuoteRe.ReplaceAllString(s, "")
	s = removeDigitCommas(s)
	s = slugDisallowed.ReplaceAllString(s, "-")
	s = strings.Trim(slugDupDash.ReplaceAllString(s, "-"), "-")
	if separator != "-" {
		s = strings.ReplaceAll(s, "-", separator)
	}
	if s == "" {
		return "unknown"
	}
	return s
}

func transliterate(s string) string {
	var b strings.Builder
	for _, r := range s {
		if r < 0x80 {
			b.WriteRune(r)
		} else {
			b.WriteString(Transliterate(r))
		}
	}
	return b.String()
}

// removeDigitCommas implements re.sub(r'(?<=\d),(?=\d)', ”, s).
func removeDigitCommas(s string) string {
	if !strings.Contains(s, ",") {
		return s
	}
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] == ',' && i > 0 && i+1 < len(s) && isDigit(s[i-1]) && isDigit(s[i+1]) {
			continue
		}
		b.WriteByte(s[i])
	}
	return b.String()
}

func isDigit(c byte) bool { return c >= '0' && c <= '9' }
