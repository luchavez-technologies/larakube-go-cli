// Package redact hides credentials in text that an app printed.
package redact

import (
	"bufio"
	"errors"
	"io"
	"regexp"
	"strings"
)

const hidden = "••••••"

// Redactor hides the value after anything that names a credential, one line at a time. It follows the same rules
// as the PHP LaraKube CLI, and also knows password=value.
type Redactor struct {
	word, pair, color, sentence *regexp.Regexp
}

// New returns a Redactor.
func New() *Redactor {
	return &Redactor{
		word:     regexp.MustCompile(`(?i)\bpass(word|phrase)?\b|secret|token|api[ _-]?key|private[ _-]?key|credential|\blogin\b`),
		pair:     regexp.MustCompile(`(?i)((?:pass(?:word|wd|phrase)?|secret|token|api[_-]?key|private[_-]?key)[a-z0-9_-]*=)("[^"]*"|'[^']*'|[^\s&"']+)`),
		color:    regexp.MustCompile("\x1b\\[[0-9;]*m"),
		sentence: regexp.MustCompile(`[.!?]\s`),
	}
}

// Copy writes every line of in to out with its credentials hidden. A label that ends its line hides the next one.
func (r *Redactor) Copy(out io.Writer, in io.Reader) error {
	reader := bufio.NewReader(in)
	hideNext := false

	for {
		line, err := reader.ReadString('\n')
		if line != "" {
			var text string
			text, hideNext = r.line(strings.TrimRight(line, "\r\n"), hideNext)
			if _, err := io.WriteString(out, text+"\n"); err != nil {
				return err
			}
		}
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
	}
}

// line hides one line's credentials, and says whether the next line is one.
func (r *Redactor) line(text string, hide bool) (string, bool) {
	plain := strings.TrimSpace(r.color.ReplaceAllString(text, ""))
	if plain == "" {
		return text, hide
	}
	if hide {
		return hidden, false
	}

	colon := r.value(plain)
	switch {
	case colon < 0:
		return r.pair.ReplaceAllString(text, "${1}"+hidden), false
	case colon == len(plain)-1:
		return text, true
	default:
		return r.pair.ReplaceAllString(plain[:colon+1], "${1}"+hidden) + " " + hidden, false
	}
}

// value finds the colon that a credential's value follows, or -1. A colon after a sentence, a quoted name or a
// command isn't one: "The token is old. Reason: expired" hides nothing.
func (r *Redactor) value(plain string) int {
	for offset := 0; offset < len(plain); {
		found := r.word.FindStringIndex(plain[offset:])
		if found == nil {
			return -1
		}
		start := offset + found[0]

		colon := label(plain, start)
		if colon < 0 {
			if offset == 0 {
				// "Admin: password Pw-1" names the credential after a label instead.
				return labelBefore(plain, start)
			}

			return -1
		}

		between := plain[start:colon]
		if !strings.ContainsAny(between, "`'") && !r.sentence.MatchString(between) {
			return colon
		}
		offset = colon + 1
	}

	return -1
}

// label finds the first colon from offset that ends a label. Those in https:// and 12:30 don't.
func label(text string, offset int) int {
	for i := offset; i < len(text); i++ {
		if text[i] == ':' && !strings.HasPrefix(text[i:], "://") && !isClock(text, i) {
			return i
		}
	}

	return -1
}

// labelBefore finds the colon right before a word, or -1.
func labelBefore(text string, word int) int {
	before := strings.TrimRight(text[:word], " \t")
	if !strings.HasSuffix(before, ":") {
		return -1
	}

	return len(before) - 1
}

func isClock(text string, colon int) bool {
	return colon > 0 && colon+1 < len(text) && isDigit(text[colon-1]) && isDigit(text[colon+1])
}

func isDigit(b byte) bool {
	return b >= '0' && b <= '9'
}
