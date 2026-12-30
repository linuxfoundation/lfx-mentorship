// Copyright The Linux Foundation and each contributor to LFX.
// SPDX-License-Identifier: MIT

package models

import (
	"net/url"
	"strconv"
	"strings"
)

// ProfileLinkURL returns the web address of a LinkedIn or GitHub profile link, or "" when value is
// not one: only an http or https address that a browser can open is safe to link to. An address with
// a user name is refused, since https://github.com@example.org opens example.org. An address typed
// without a scheme, such as github.com/alice, gets https.
func ProfileLinkURL(value string) string {
	value = strings.TrimSpace(value)
	// A dot before the first colon means a host, as in github.com:443/alice, not a scheme.
	scheme, _, hasColon := strings.Cut(value, ":")
	if hasColon && !strings.Contains(scheme, ".") {
		parsed, err := url.Parse(value)
		if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || !hasWebHost(parsed) {
			return ""
		}
		return value
	}
	value = "https://" + value
	parsed, err := url.Parse(value)
	if err != nil || !hasWebHost(parsed) {
		return ""
	}
	// Without its scheme, a bare word is not a web address.
	host := parsed.Hostname()
	if !strings.Contains(host, ".") || strings.Trim(host, ".") != host {
		return ""
	}
	return value
}

// hasWebHost reports whether address has a host that a browser accepts, and no user name. url.Parse
// lets through some host characters and port numbers that browsers refuse.
func hasWebHost(address *url.URL) bool {
	host := address.Hostname()
	if address.User != nil || host == "" || strings.ContainsAny(host, "%<>[]") {
		return false
	}
	if port := address.Port(); port != "" {
		_, err := strconv.ParseUint(port, 10, 16)
		return err == nil
	}
	return true
}
