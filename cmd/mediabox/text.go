package main

import (
	"fmt"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf16"
	"unicode/utf8"
)

// hidden says if a character is a control character, or another one that cannot be
// seen, such as those that change the direction of the text.
func hidden(r rune) bool {
	return !unicode.IsPrint(r) || unicode.In(r, unicode.Other_Default_Ignorable_Code_Point, unicode.Variation_Selector)
}

// clean returns text that is safe in a terminal. Everything that is not constant
// has to go through it. Text with hidden characters is quoted and has escapes for
// them. So is empty text.
func clean(text string) string {
	if text != "" && utf8.ValidString(text) && !strings.ContainsFunc(text, hidden) {
		return text
	}
	quoted := strconv.Quote(text)
	if !strings.ContainsFunc(quoted, hidden) {
		return quoted
	}
	// It leaves some of them as they are.
	var safe strings.Builder
	for _, r := range quoted {
		if hidden(r) {
			safe.WriteString(strings.Trim(strconv.QuoteRuneToASCII(r), "'"))
		} else {
			safe.WriteRune(r)
		}
	}
	return safe.String()
}

// maxText is how many characters of a tag the summary shows.
const maxText = 200

// cleanTag also cuts the text.
func cleanTag(text string) string {
	count := 0
	for i := range text {
		if count == maxText {
			return clean(text[:i]) + "..."
		}
		count++
	}
	return clean(text)
}

// escape changes a document of JSON so that it is safe in a terminal, and has the
// same meaning. The package json only escapes the characters below the space. All
// others that clean would escape can only be inside of a string.
func escape(document []byte) []byte {
	safe := make([]byte, 0, len(document))
	for len(document) > 0 {
		r, size := utf8.DecodeRune(document)
		switch {
		case r == '\n' || !hidden(r):
			safe = append(safe, document[:size]...)
		case r > 0xffff:
			first, second := utf16.EncodeRune(r)
			safe = fmt.Appendf(safe, `\u%04x\u%04x`, first, second)
		default:
			safe = fmt.Appendf(safe, `\u%04x`, r)
		}
		document = document[size:]
	}
	return safe
}
