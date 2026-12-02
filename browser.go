// Copyright (c) Privasys. All rights reserved.
// Licensed under the GNU Affero General Public License v3.0. See LICENSE file for details.

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os/exec"
	"strings"
	"time"
)

const (
	maxOutput = 32 << 20 // bytes of result kept from one browser
	maxStderr = 16 << 10 // bytes of its log kept, for the error message

	maxBrowsers      = 16 // browsers running at once
	maxHeavyBrowsers = 2  // of which producing a heavy format
	slotWait         = 10 * time.Second
)

var (
	browserSlots = make(chan struct{}, maxBrowsers)
	heavySlots   = make(chan struct{}, maxHeavyBrowsers)

	// heavyFormat lists formats that can take far more memory than the page
	// itself (a 3 MB page: 1 GB for pdf, 110 MB of output for semantic_tree).
	heavyFormat = map[string]bool{"png": true, "pdf": true, "semantic_tree": true}

	errBusy     = errors.New("too many pages are being read, try again shortly")
	errNoResult = errors.New("no result from the browser")
	errTooLarge = fmt.Errorf("the result is larger than %d MB, use --dump-selector, --dump-max-bytes or another format", maxOutput>>20)
)

// acquire takes a place in slots, waiting a little for one. release gives it back.
func acquire(ctx context.Context, slots chan struct{}) (release func(), err error) {
	t := time.NewTimer(slotWait)
	defer t.Stop()
	select {
	case slots <- struct{}{}:
		return func() { <-slots }, nil
	case <-t.C:
		return nil, errBusy
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// noResultError is errNoResult with the browser's own log. The log can repeat
// what the caller sent, so it goes back to the caller and never to our log.
type noResultError struct{ detail string }

func (e noResultError) Error() string { return errNoResult.Error() + ": " + e.detail }
func (e noResultError) Unwrap() error { return errNoResult }

// capped keeps the first max bytes written and calls full, once, on any more.
// The buffer is not embedded: its ReadFrom would let io.Copy go round Write.
type capped struct {
	buf  bytes.Buffer
	max  int
	over bool
	full func()
}

func (c *capped) Write(p []byte) (int, error) {
	keep := min(len(p), c.max-c.buf.Len())
	c.buf.Write(p[:keep])
	if keep < len(p) && !c.over {
		c.over = true
		if c.full != nil {
			c.full()
		}
	}
	return len(p), nil
}

// fetchPage runs lightpanda for a validated request. --json reports the page and
// any error separately (see pageContent).
func fetchPage(ctx context.Context, req browseRequest) (string, error) {
	if heavyFormat[req.Format] {
		release, err := acquire(ctx, heavySlots)
		if err != nil {
			return "", err
		}
		defer release()
	}
	release, err := acquire(ctx, browserSlots)
	if err != nil {
		return "", err
	}
	defer release()

	blocked, err := localNetworks()
	if err != nil {
		return "", err
	}

	runCtx, stop := context.WithCancel(ctx)
	defer stop()
	cmd := exec.CommandContext(runCtx, "/bin/lightpanda", fetchArgs(req, blocked)...)
	// Not our own environment: it holds the platform's token for this container.
	cmd.Env = []string{"PATH=/usr/bin:/bin", "LIGHTPANDA_DISABLE_TELEMETRY=true"}
	stdout := &capped{max: maxOutput, full: stop}
	stderr := &capped{max: maxStderr}
	cmd.Stdout = stdout
	cmd.Stderr = stderr

	runErr := cmd.Run()
	if stdout.over {
		return "", errTooLarge
	}
	if ctx.Err() != nil {
		return "", ctx.Err()
	}
	content, err := pageContent(stdout.buf.Bytes())
	if errors.Is(err, errNoResult) {
		return "", noResultError{fmt.Sprintf("(%v) %s", runErr, strings.TrimSpace(stderr.buf.String()))}
	}
	return content, err
}

// pageContent reads the object `lightpanda fetch --json` prints for a page.
//
// A wait condition that is not met by the deadline is reported as "Timeout" (and
// exit code 1) next to whatever the page holds by then. The browse tool promises
// that content, so a timeout is not a failure here. Any other error is.
func pageContent(out []byte) (string, error) {
	var page struct {
		Content string  `json:"content"`
		Error   *string `json:"error"`
	}
	if err := json.Unmarshal(out, &page); err != nil {
		return "", errNoResult
	}
	if page.Error != nil && *page.Error != "Timeout" {
		return "", errors.New(*page.Error)
	}
	return page.Content, nil
}

// localNetworks is what no page may ever connect to: this app itself (its
// /configure and /browse have no caller check of their own), the rest of the
// container network with the enclave manager's gateway address, and cloud
// metadata. The manager may also listen on the VM's own address, which we cannot
// know from here. Private networks further away stay reachable
// for plain page reads, so an owner can use the tool on internal sites.
func localNetworks() ([]string, error) {
	nets := []string{"127.0.0.0/8", "0.0.0.0/8", "169.254.0.0/16", "::/128", "::1/128", "fe80::/10"}
	addrs, err := net.InterfaceAddrs()
	if err != nil {
		return nil, fmt.Errorf("list local networks: %w", err)
	}
	for _, a := range addrs {
		if n, ok := a.(*net.IPNet); ok && !n.IP.IsLoopback() && !n.IP.IsLinkLocalUnicast() {
			ones, _ := n.Mask.Size()
			nets = append(nets, fmt.Sprintf("%s/%d", n.IP.Mask(n.Mask), ones))
		}
	}
	return nets, nil
}
