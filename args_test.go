// Copyright (c) Privasys. All rights reserved.
// Licensed under the GNU Affero General Public License v3.0. See LICENSE file for details.

package main

import (
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestCheckArgs(t *testing.T) {
	for _, tc := range []struct {
		name       string
		args       []string
		restricted bool
		ok         bool
	}{
		{"none", nil, false, true},
		{"switch and values", []string{"--with-frames", "--strip-mode", "clutter", "--strip-mode", "js"}, false, true},
		{"header", []string{"--http-header", "Accept-Language: fr"}, false, true},
		{"script", []string{"--inject-script", "var a = 1;\nvar b = 2;"}, false, true},
		{"script under a domain policy", []string{"--inject-script", "fetch('https://other')"}, true, false},
		{"wait script under a domain policy", []string{"--wait-script", "true"}, true, false},
		{"frames under a domain policy", []string{"--with-frames"}, true, false},
		{"alternate under a domain policy", []string{"--markdown-alternate"}, true, false},
		{"other flags under a domain policy", []string{"--strip-mode", "js"}, true, true},
		{"cors off", []string{"--disable-features", "cors"}, false, false},
		{"unblock a network", []string{"--block-cidrs", "-127.0.0.0/8"}, false, false},
		{"header not ascii", []string{"--http-header", "Authorization: s3crłt"}, false, false},

		{"file read", []string{"--cookie", "/etc/passwd"}, false, false},
		{"file write", []string{"--cookie-jar", "/tmp/x"}, false, false},
		{"script file", []string{"--inject-script-file", "/etc/passwd"}, false, false},
		{"tls off", []string{"--insecure-disable-tls-host-verification"}, false, false},
		{"proxy", []string{"--http-proxy", "http://x"}, false, false},
		{"joined form", []string{"--strip-mode=js"}, false, false},
		{"upper case", []string{"--WITH-FRAMES"}, false, false},
		{"second url", []string{"https://other.example"}, false, false},
		{"flag as value", []string{"--strip-mode", "--cookie"}, false, false},
		{"flag after a switch", []string{"--with-frames", "--cookie", "/etc/passwd"}, false, false},
		{"missing value", []string{"--strip-mode"}, false, false},
		{"empty value", []string{"--strip-mode", ""}, false, false},
		{"nul", []string{"--locale", "fr\x00"}, false, false},
		{"host header", []string{"--http-header", "hOsT: internal"}, false, false},
		{"host header with space", []string{"--http-header", "Host : internal"}, false, false},
		{"header without a colon", []string{"--http-header", "Host"}, false, false},
		{"header line break", []string{"--http-header", "A: b\r\nHost: internal"}, false, false},
		{"too many", slices.Repeat([]string{"--with-frames"}, maxArgs+1), false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := checkArgs(tc.args, tc.restricted); (err == nil) != tc.ok {
				t.Errorf("err = %v, want ok = %v", err, tc.ok)
			}
		})
	}
}

func TestFetchArgs(t *testing.T) {
	const start = "fetch --json --dump markdown --wait-until load --block-cidrs 127.0.0.0/8 "
	for _, tc := range []struct {
		args []string
		want string
	}{
		{nil, "--user-agent x/1 --load-resources iframe"},
		{[]string{"--load-resources", "none"}, "--user-agent x/1 --load-resources none"},
		{[]string{"--http-header", "A: b"}, "--block-private-networks --user-agent x/1 --load-resources iframe --http-header A: b"},
		{[]string{"--wait-script", "1"}, "--block-private-networks --user-agent x/1 --load-resources iframe --wait-script 1"},
		{[]string{"--inject-script", "1"}, "--block-private-networks --user-agent x/1 --load-resources iframe --inject-script 1"},
	} {
		req := browseRequest{URL: "https://example.com", Format: "markdown", WaitUntil: "load", UserAgent: "x/1", Args: tc.args}
		if got, want := strings.Join(fetchArgs(req, []string{"127.0.0.0/8"}), " "), start+tc.want+" https://example.com"; got != want {
			t.Errorf("got  %s\nwant %s", got, want)
		}
	}
}

func TestLocalNetworksCoverOwnAddresses(t *testing.T) {
	blocked, err := localNetworks()
	if err != nil {
		t.Fatal(err)
	}
	var nets []*net.IPNet
	for _, b := range blocked {
		_, n, err := net.ParseCIDR(b)
		if err != nil {
			t.Fatalf("%s: %v", b, err)
		}
		nets = append(nets, n)
	}
	addrs, _ := net.InterfaceAddrs()
	for _, a := range addrs {
		ip := a.(*net.IPNet).IP
		if !slices.ContainsFunc(nets, func(n *net.IPNet) bool { return n.Contains(ip) }) {
			t.Errorf("own address %s is not blocked", ip)
		}
	}
}

func TestCapped(t *testing.T) {
	stops := 0
	c := &capped{max: 5, full: func() { stops++ }}
	// io.Copy, as os/exec does it.
	for _, s := range []string{"abc", "def", "ghi"} {
		if n, err := io.Copy(c, io.LimitReader(strings.NewReader(s), 3)); n != 3 || err != nil {
			t.Fatalf("Copy = %d, %v", n, err)
		}
	}
	if c.buf.String() != "abcde" || !c.over || stops != 1 {
		t.Errorf("kept %q, over %v, stops %d", c.buf.String(), c.over, stops)
	}
}

func TestAcquireRefusesWhenFull(t *testing.T) {
	slots := make(chan struct{}, 1)
	release, err := acquire(context.Background(), slots)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	if _, err := acquire(ctx, slots); err == nil {
		t.Error("second acquire succeeded")
	}
	release()
	if _, err := acquire(context.Background(), slots); err != nil {
		t.Errorf("after release: %v", err)
	}
}

func TestBrowseRefusesBadOptions(t *testing.T) {
	for _, body := range []string{
		`{"url":"https://example.com","args":["--cookie","/etc/passwd"]}`,
		`{"url":"https://example.com","user_agent":"--cookie"}`,
		`{"url":"https://example.com","user_agent":"a\r\nHost: b"}`,
		`{"url":"https://example.com","wait_selector":"--cookie"}`,
		`{"url":"https://example.com","format":"nope"}`,
		`{"url":"https://example.com"} {}`,
		`{"url":"https://example.com"} trailing`,
	} {
		w := httptest.NewRecorder()
		handleBrowse(w, httptest.NewRequest(http.MethodPost, "/browse", strings.NewReader(body)))
		if w.Code != http.StatusBadRequest {
			t.Errorf("%s: status %d, want 400", body, w.Code)
		}
	}
}

func TestWriteJSONKeepsMarkup(t *testing.T) {
	w := httptest.NewRecorder()
	writeJSON(w, http.StatusOK, browseResponse{Content: "<b>&</b>"})
	if !strings.Contains(w.Body.String(), `"<b>&</b>"`) {
		t.Errorf("markup was escaped: %s", w.Body)
	}
}

// The new options are described twice: in privasys.json and in the MCP adapter.
func TestManifestMatchesDescriptor(t *testing.T) {
	raw, err := os.ReadFile("privasys.json")
	if err != nil {
		t.Fatal(err)
	}
	var manifest struct {
		Tools []struct {
			InputSchema struct {
				Properties map[string]map[string]any `json:"properties"`
			} `json:"inputSchema"`
		} `json:"tools"`
	}
	if err := json.Unmarshal(raw, &manifest); err != nil {
		t.Fatal(err)
	}
	raw, _ = json.Marshal(browseToolDescriptor)
	var served struct {
		InputSchema struct {
			Properties map[string]map[string]any `json:"properties"`
		} `json:"input_schema"`
	}
	if err := json.Unmarshal(raw, &served); err != nil {
		t.Fatal(err)
	}
	for name, want := range manifest.Tools[0].InputSchema.Properties {
		delete(want, "default") // only the manifest carries defaults
		if got := served.InputSchema.Properties[name]; !reflect.DeepEqual(got, want) {
			t.Errorf("%s differs:\nserved   %v\nmanifest %v", name, got, want)
		}
	}
	for flag := range allowedFlags {
		if !strings.Contains(argsDescription, flag) {
			t.Errorf("argsDescription does not mention %s", flag)
		}
	}
}
