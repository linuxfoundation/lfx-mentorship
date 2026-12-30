// Copyright The Linux Foundation and each contributor to LFX.
// SPDX-License-Identifier: MIT

package models

import (
	"net/url"
	"strings"
)

// ProfileLinkURL returns the web address of a LinkedIn or GitHub profile link, or "" when value is
// not one: only an http or https address with a host is safe to link to. An address typed without a
// scheme, such as github.com/alice, gets https.
func ProfileLinkURL(value string) string {
	value = strings.TrimSpace(value)
	parsed, err := url.Parse(value)
	if err != nil {
		return ""
	}
	if parsed.Scheme == "http" || parsed.Scheme == "https" {
		if parsed.Hostname() == "" {
			return ""
		}
		return value
	}
	if parsed.Scheme != "" || parsed.Host != "" {
		return ""
	}
	// A bare word, a path or an email address is not a web address without its scheme.
	withScheme, err := url.Parse("https://" + value)
	if err != nil || withScheme.User != nil {
		return ""
	}
	host := withScheme.Hostname()
	if !strings.Contains(host, ".") || strings.Trim(host, ".") != host {
		return ""
	}
	return "https://" + value
}
