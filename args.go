// Copyright (c) Privasys. All rights reserved.
// Licensed under the GNU Affero General Public License v3.0. See LICENSE file for details.

package main

import (
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
)

// maxArgs bounds the caller's `args` list.
const maxArgs = 64

// flagSpec describes a `lightpanda fetch` flag a caller may pass in `args`.
type flagSpec struct {
	value  bool // takes a value, as the next element
	script bool // runs caller JavaScript in the page
	// Returns content from hosts the page points to, or (script) can ask for it.
	// Refused while the owner limits which domains may be opened.
	otherHosts bool
	// Lets the caller shape requests beyond a plain page read, so the request is
	// kept off private networks.
	publicOnly bool
}

// allowedFlags is every flag accepted in `args`. It is an allow-list on purpose:
// a flag added by a future lightpanda stays refused until someone looks at it.
//
// Left out: flags that name a file or directory (--cookie, --cookie-jar,
// --ca-cert, --ca-path, --inject-script-file, --wait-script-file,
// --http-cache-dir, --adblock-lists, --render-font, --web-bot-auth-key-file),
// that weaken TLS or CORS (--insecure-disable-tls-host-verification,
// --disable-features), that send the traffic through someone else (--http-proxy,
// --proxy-bearer-token), and engine, log and resource-limit flags. --dump,
// --user-agent, --wait-until, --wait-selector and --wait-ms have their own request
// fields.
var allowedFlags = map[string]flagSpec{
	"--block-private-networks": {},
	"--block-urls":             {value: true},
	"--dump-max-bytes":         {value: true},
	"--dump-selector":          {value: true},
	"--http-connect-timeout":   {value: true},
	"--http-header":            {value: true, publicOnly: true},
	"--http-timeout":           {value: true},
	"--http-version":           {value: true},
	"--inject-script":          {value: true, script: true, otherHosts: true, publicOnly: true},
	"--load-resources":         {value: true},
	"--locale":                 {value: true},
	"--markdown-alternate":     {otherHosts: true},
	"--obey-robots":            {},
	"--png-mode":               {value: true},
	"--strip-mode":             {value: true},
	"--terminate-ms":           {value: true},
	"--timezone":               {value: true},
	"--user-agent-suffix":      {value: true},
	"--wait-script":            {value: true, script: true, otherHosts: true, publicOnly: true},
	"--with-base":              {},
	"--with-frames":            {otherHosts: true},
}

// checkArgs validates the caller's extra flags. restricted says the owner limits
// which domains may be opened.
func checkArgs(args []string, restricted bool) error {
	if len(args) > maxArgs {
		return fmt.Errorf("args: at most %d elements", maxArgs)
	}
	for i := 0; i < len(args); i++ {
		flag := args[i]
		spec, ok := allowedFlags[flag]
		if !ok {
			return fmt.Errorf("args: %q is not an accepted option", flag)
		}
		if spec.otherHosts && restricted {
			return fmt.Errorf("args: %s is not available while the allowed-domains policy is set", flag)
		}
		if !spec.value {
			continue
		}
		i++
		if i == len(args) {
			return fmt.Errorf("args: %s needs a value", flag)
		}
		check := checkLine
		if spec.script {
			check = checkValue // a script may span lines
		}
		if err := check(flag, args[i]); err != nil {
			return err
		}
		if flag == "--http-header" {
			if err := checkHeader(args[i]); err != nil {
				return err
			}
		}
	}
	return nil
}

// checkValue refuses a value that lightpanda could take for another flag.
func checkValue(name, v string) error {
	if v == "" || strings.HasPrefix(v, "-") || strings.ContainsRune(v, 0) {
		return fmt.Errorf("%s: the value must not be empty, start with '-' or contain a NUL", name)
	}
	return nil
}

// checkLine is checkValue for a value that must be plain text on one line.
func checkLine(name, v string) error {
	for _, c := range v {
		if c < ' ' || c > '~' {
			return fmt.Errorf("%s: only printable ASCII characters are allowed", name)
		}
	}
	return checkValue(name, v)
}

// checkHeader refuses the headers that name the host or frame the request: Host
// could name a site the domain policy forbids. It does not try to list every
// header some site's proxy might act on.
func checkHeader(h string) error {
	name, _, ok := strings.Cut(h, ":")
	if !ok || !isToken(name) {
		return errors.New(`--http-header: use the form "Name: Value"`)
	}
	switch strings.ToLower(name) {
	case "host", "connection", "content-length", "transfer-encoding", "te", "trailer", "upgrade":
		return fmt.Errorf("--http-header: %s cannot be set", name)
	}
	return nil
}

// isToken reports whether s is made of the letters, digits, '-' and '_' that
// real header names use.
func isToken(s string) bool {
	for _, c := range s {
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '-' || c == '_') {
			return false
		}
	}
	return s != ""
}

// fetchArgs builds the lightpanda command line for a validated request. blocked is
// the networks no page may connect to; lightpanda checks them on the address it
// connects to, after DNS, for every request a page makes.
func fetchArgs(req browseRequest, blocked []string) []string {
	args := []string{"fetch", "--json", "--dump", req.Format, "--wait-until", req.WaitUntil}
	for _, n := range blocked {
		args = append(args, "--block-cidrs", n)
	}
	// A value never matches a flag here: checkValue refuses a leading dash.
	if slices.ContainsFunc(req.Args, func(a string) bool { return allowedFlags[a].publicOnly }) &&
		!slices.Contains(req.Args, "--block-private-networks") {
		args = append(args, "--block-private-networks")
	}
	if req.WaitSelector != "" {
		args = append(args, "--wait-selector", req.WaitSelector)
	}
	if req.WaitMs > 0 {
		args = append(args, "--wait-ms", strconv.Itoa(req.WaitMs))
	}
	if req.UserAgent != "" {
		args = append(args, "--user-agent", req.UserAgent)
	}
	// Since 0.4.0 lightpanda loads no iframes unless asked to. Their text is only in
	// the dump with --with-frames, but some pages fill themselves in from a frame's
	// message. A caller's own --load-resources replaces this.
	if !slices.Contains(req.Args, "--load-resources") {
		args = append(args, "--load-resources", "iframe")
	}
	args = append(args, req.Args...)
	return append(args, req.URL)
}
