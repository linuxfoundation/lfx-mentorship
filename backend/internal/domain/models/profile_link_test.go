// Copyright The Linux Foundation and each contributor to LFX.
// SPDX-License-Identifier: MIT

package models

import "testing"

func TestProfileLinkURL(t *testing.T) {
	for value, want := range map[string]string{
		"https://github.com/alice":          "https://github.com/alice",
		"http://github.com/alice":           "http://github.com/alice",
		"HTTPS://github.com/alice":          "HTTPS://github.com/alice",
		" https://github.com/alice\n":       "https://github.com/alice",
		"https://linkedin.com/in/a?x=1#top": "https://linkedin.com/in/a?x=1#top",
		"github.com/alice":                  "https://github.com/alice",
		"www.linkedin.com/in/alice":         "https://www.linkedin.com/in/alice",
		"github.com:443/alice":              "https://github.com:443/alice",
		"https://github.com:65535/alice":    "https://github.com:65535/alice",
		"github.com/alice?from=https://x.y": "https://github.com/alice?from=https://x.y",

		"":                               "",
		"  ":                             "",
		"javascript:alert(1)":            "",
		" JavaScript:alert(1)":           "",
		"java\tscript:alert(1)":          "",
		"javascript://github.com/%0aa":   "",
		"data:text/html,<script>":        "",
		"ftp://github.com/alice":         "",
		"mailto:alice@example.org":       "",
		"https://":                       "",
		"https:///alice":                 "",
		"https://:443/alice":             "",
		"https:github.com/alice":         "",
		"https://github.com@evil.org/a":  "",
		"https://github.com\\@evil.org":  "",
		"https://github.com:65536/alice": "",
		"github.com:65536/alice":         "",
		"github.com:alice":               "",
		"https://example%25.org/alice":   "",
		"example%25.org/alice":           "",
		"https://a<b.org/alice":          "",
		"https://github.com]/alice":      "",
		"alice.smith:secret@evil.org":    "",
		"//github.com/alice":             "",
		"/in/alice":                      "",
		"../alice":                       "",
		"alice":                          "",
		"@alice":                         "",
		"n/a":                            "",
		"alice@example.org":              "",
		"ask me. thanks":                 "",
	} {
		if got := ProfileLinkURL(value); got != want {
			t.Errorf("ProfileLinkURL(%q) = %q; want %q", value, got, want)
		}
	}
}
