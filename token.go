package packer

import "unicode"

// countTokens implements the packing token rule:
//   - one token per Han character;
//   - one token per four characters of a run of letters/digits, rounded up;
//   - punctuation and whitespace cost nothing.
//
// The ellipsis appended by truncation is counted separately by the caller.
func countTokens(s string) int {
	tokens := 0
	run := 0
	for _, r := range s {
		switch {
		case unicode.Is(unicode.Han, r):
			// The partial run has already contributed its rounded-up token
			// incrementally; reset the run without adding another.
			run = 0
			tokens++
		case unicode.IsLetter(r) || unicode.IsDigit(r):
			run++
			if run%4 == 1 {
				tokens++
			}
		default:
			run = 0
		}
	}
	return tokens
}

// truncatePrefix returns the longest rune prefix of s whose token count does
// not exceed limit, together with that prefix's token count. Trailing
// punctuation and whitespace cost nothing, so the longest prefix naturally
// includes them.
func truncatePrefix(s string, limit int) (string, int) {
	if limit <= 0 {
		return "", 0
	}
	tokens := 0
	run := 0
	cut := 0
	for i, r := range []rune(s) {
		switch {
		case unicode.Is(unicode.Han, r):
			if tokens+1 > limit {
				return string([]rune(s)[:cut]), tokens
			}
			run = 0
			tokens++
		case unicode.IsLetter(r) || unicode.IsDigit(r):
			run++
			add := 0
			if run%4 == 1 {
				add = 1
			}
			if tokens+add > limit {
				return string([]rune(s)[:cut]), tokens
			}
			tokens += add
		default:
			run = 0
		}
		cut = i + 1
	}
	return s, tokens
}
