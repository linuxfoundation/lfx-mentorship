// Copyright The Linux Foundation and each contributor to LFX.
// SPDX-License-Identifier: MIT

package domain

import "unicode"

// IsNameControl reports whether r is a control character or one that reorders the text around it
// (the bidirectional embeddings, overrides, and isolates). Neither belongs in a program's or
// person's name. Joiners and direction marks do: Persian, Indic, and Arabic names use them.
func IsNameControl(r rune) bool {
	return unicode.IsControl(r) || (r >= '\u202A' && r <= '\u202E') || (r >= '\u2066' && r <= '\u2069')
}
