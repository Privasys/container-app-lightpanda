// Copyright (c) Privasys. All rights reserved.
// Licensed under the GNU Affero General Public License v3.0. See LICENSE file for details.

// container-app-lightpanda is a lightweight HTTP API server that wraps the
// Lightpanda headless browser. It exposes AI-tool endpoints that can be
// discovered and invoked via the Privasys MCP (Model Context Protocol)
// standard for container apps.
//
// Each tool maps to an HTTP POST endpoint. The management service proxies
// MCP tool invocations to these endpoints through the TDX enclave.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"strings"
	"sync"
	"syscall"
	"time"
)

func main() {
	// The platform injects $PORT (host networking, so the listen port is the
	// host port). It is required — there is no hard-coded fallback port.
	port := os.Getenv("PORT")
	if port == "" {
		log.Fatal("PORT environment variable is required")
	}

	mux := http.NewServeMux()
	mux.HandleFunc("/browse", handleBrowse)
	mux.HandleFunc("/configure", handleConfigure)
	mux.HandleFunc("/health", handleHealth)
	mux.HandleFunc("/healthz", handleHealth)
	// MCP-compatible endpoints so any MCP-aware agent (confidential-ai
	// orchestrator) can discover and invoke this tool over HTTP.
	mux.HandleFunc("/api/v1/mcp/tools", handleMCPTools)
	mux.HandleFunc("/api/v1/mcp/tools/", handleMCPInvoke)

	srv := &http.Server{
		Addr:         ":" + port,
		Handler:      mux,
		ReadTimeout:  30 * time.Second,
		WriteTimeout: 120 * time.Second,
	}

	go func() {
		log.Printf("lightpanda-api listening on :%s", port)
		if err := srv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			log.Fatalf("listen: %v", err)
		}
	}()

	quit := make(chan os.Signal, 1)
	signal.Notify(quit, syscall.SIGTERM, syscall.SIGINT)
	<-quit
	log.Println("shutting down…")

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	srv.Shutdown(ctx)
}

// ---------------------------------------------------------------------------
//  /browse — fetch a URL and return its content
// ---------------------------------------------------------------------------

type browseRequest struct {
	URL    string `json:"url"`
	Format string `json:"format"` // see validFormat (default: "markdown")

	// Wait strategy — controls when the page DOM is captured. Without one,
	// the page is dumped at "load", before content that arrives via async
	// fetch/XHR has rendered. Pages that build their content client-side
	// (search results, dashboards, SPAs) need to wait for the network to
	// settle or for a specific element to appear.
	WaitUntil    string `json:"wait_until"`    // see validWaitUntil (default: networkidle)
	WaitSelector string `json:"wait_selector"` // CSS selector to wait for before dumping
	WaitMs       int    `json:"wait_ms"`       // timeout cap for the wait condition, in ms

	UserAgent string   `json:"user_agent"` // replaces lightpanda's own User-Agent
	Args      []string `json:"args"`       // more `lightpanda fetch` flags, see allowedFlags
}

// validWaitUntil is the lifecycle-event whitelist accepted by lightpanda's
// `fetch --wait-until`. Anything else is rejected so a bad value can't reach
// the subprocess. (networkalmostidle added in lightpanda 0.3.2.)
var validWaitUntil = map[string]bool{
	"load": true, "domcontentloaded": true, "networkidle": true, "networkalmostidle": true, "done": true,
	"settled": true,
}

// validFormat is what `fetch --dump` can produce. png and pdf come back as base64.
var validFormat = map[string]bool{
	"markdown": true, "html": true, "semantic_tree": true, "semantic_tree_text": true,
	"structured_data": true, "png": true, "pdf": true,
}

const (
	// 'networkidle' (capture when the network goes quiet) is the default: fast and
	// good for most pages. 'done' (wait for all page operations) is available for
	// fully-rendered capture but is slower and not always better.
	defaultWaitUntil = "networkidle"
	maxWaitMs        = 30000 // hard cap on the wait deadline (lightpanda default: 5000)
)

type browseResponse struct {
	URL     string `json:"url"`
	Format  string `json:"format"`
	Content string `json:"content"`
}

func handleBrowse(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeError(w, http.StatusMethodNotAllowed, "POST required")
		return
	}

	var req browseRequest
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20))
	err := dec.Decode(&req)
	if err == nil {
		// Read to the end: net/http only notices a caller who leaves once the body
		// is consumed, and that is what stops the browser.
		if _, end := dec.Token(); end != io.EOF {
			err = errors.New("data after the JSON body")
		}
	}
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON body")
		return
	}

	if req.URL == "" {
		writeError(w, http.StatusBadRequest, "url is required")
		return
	}

	// Validate URL scheme
	if !strings.HasPrefix(req.URL, "http://") && !strings.HasPrefix(req.URL, "https://") {
		writeError(w, http.StatusBadRequest, "url must start with http:// or https://")
		return
	}

	// Enforce the owner-configured fetch policy (see /configure).
	if !hostAllowed(req.URL) {
		writeError(w, http.StatusForbidden, "this host is not in the configured allowed-domains policy")
		return
	}

	if req.Format == "" {
		req.Format = "markdown"
	}
	if !validFormat[req.Format] {
		writeError(w, http.StatusBadRequest, "format must be one of: markdown, html, semantic_tree, semantic_tree_text, structured_data, png, pdf")
		return
	}

	if req.WaitUntil == "" {
		req.WaitUntil = defaultWaitUntil
	}
	if !validWaitUntil[req.WaitUntil] {
		writeError(w, http.StatusBadRequest, "wait_until must be one of: load, domcontentloaded, networkidle, networkalmostidle, done, settled")
		return
	}
	req.WaitMs = min(max(req.WaitMs, 0), maxWaitMs)

	if req.WaitSelector != "" {
		if err := checkValue("wait_selector", req.WaitSelector); err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
	}
	if req.UserAgent != "" {
		if err := checkLine("user_agent", req.UserAgent); err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
	}
	if err := checkArgs(req.Args, hostsRestricted()); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), 90*time.Second)
	defer cancel()

	content, err := fetchPage(ctx, req)
	if errors.Is(err, errBusy) {
		writeError(w, http.StatusServiceUnavailable, err.Error())
		return
	}
	if err != nil {
		logged := err
		if errors.Is(err, errNoResult) {
			logged = errNoResult
		}
		log.Printf("[browse] error fetching %s: %v", req.URL, logged)
		writeError(w, http.StatusBadGateway, fmt.Sprintf("fetch failed: %v", err))
		return
	}

	writeJSON(w, http.StatusOK, browseResponse{
		URL:     req.URL,
		Format:  req.Format,
		Content: content,
	})
}

// ---------------------------------------------------------------------------
//  /configure — owner-set fetch policy (OPTIONAL)
// ---------------------------------------------------------------------------
//
// The manifest declares this in an `configure` section marked optional with a
// default of "*", so the platform does NOT freeze the app: it serves straight
// away and may fetch any host. The owner may POST here at any time to RESTRICT
// the tool to specific domains (set "*" to go back to any). The policy is
// in-memory, so it resets to the allow-any default on every restart.

var (
	policyMu       sync.RWMutex
	allowedDomains []string // lower-cased domains; subdomains allowed
	// Default to allow-any so the tool works out of the box (optional config);
	// /configure may flip this off and set an explicit allowedDomains list.
	allowAllHosts = true
)

type configureRequest struct {
	AllowedDomains string `json:"allowed_domains"`
}

func handleConfigure(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeError(w, http.StatusMethodNotAllowed, "POST required")
		return
	}
	var req configureRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON body")
		return
	}
	var list []string
	all := false
	for _, d := range strings.Split(req.AllowedDomains, ",") {
		d = strings.ToLower(strings.TrimSpace(d))
		switch {
		case d == "":
			continue
		case d == "*":
			all = true
		default:
			list = append(list, d)
		}
	}
	if !all && len(list) == 0 {
		writeError(w, http.StatusBadRequest,
			"allowed_domains is required: a comma-separated list of domains, or * for any")
		return
	}
	policyMu.Lock()
	allowedDomains = list
	allowAllHosts = all
	policyMu.Unlock()
	// Returning 2xx lifts the manager's configure-then-freeze gate.
	writeJSON(w, http.StatusOK, map[string]string{"status": "configured"})
}

// hostsRestricted reports whether the owner limits which domains may be opened.
func hostsRestricted() bool {
	policyMu.RLock()
	defer policyMu.RUnlock()
	return !allowAllHosts
}

// hostAllowed reports whether the fetch policy permits the given URL's host.
func hostAllowed(rawurl string) bool {
	policyMu.RLock()
	defer policyMu.RUnlock()
	if allowAllHosts {
		return true
	}
	u, err := url.Parse(rawurl)
	if err != nil {
		return false
	}
	host := strings.ToLower(u.Hostname())
	for _, d := range allowedDomains {
		if host == d || strings.HasSuffix(host, "."+d) {
			return true
		}
	}
	return false
}

// ---------------------------------------------------------------------------
//  /health
// ---------------------------------------------------------------------------

func handleHealth(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

// ---------------------------------------------------------------------------
//  /api/v1/mcp/tools[/<name>] — MCP discovery + invoke adapter
// ---------------------------------------------------------------------------

// Kept the same as in privasys.json (TestManifestMatchesDescriptor).
const (
	formatDescription    = "How to return the page: 'markdown' (default, readable), 'html' (raw), 'structured_data' (JSON-LD, OpenGraph and meta tags), 'semantic_tree' or 'semantic_tree_text' (page structure), 'png' or 'pdf' (base64)."
	userAgentDescription = "Replaces the User-Agent header the browser sends. Leave unset unless the user asks for a specific value. Lightpanda refuses any value containing 'Mozilla'."
	argsDescription      = "Optional extra `lightpanda fetch` options, one list element per word, for example [\"--strip-mode\", \"clutter\", \"--with-frames\"]. Accepted: --strip-mode, --dump-selector, --dump-max-bytes, --with-frames (html only), --with-base, --markdown-alternate, --png-mode, --load-resources, --locale, --timezone, --http-header, --http-version, --http-timeout, --http-connect-timeout, --user-agent-suffix, --obey-robots, --block-private-networks, --block-urls, --terminate-ms, --wait-script, --inject-script. A header set with --http-header goes to every host the page contacts, so do not put credentials in it. With --http-header or a script option, private network addresses cannot be reached."
)

var browseToolDescriptor = map[string]any{
	"name":        "browse",
	"description": "Fetch a web page by URL and return its readable content as Markdown (or HTML). Use this to read the full content of a specific page — a URL the user gives you, or a result found via web search — when a search snippet is not enough to answer. For pages that build their content in the browser (search results, dashboards, single-page apps), use the wait_* parameters so the dynamically loaded content is captured.",
	"input_schema": map[string]any{
		"type": "object",
		"properties": map[string]any{
			"url": map[string]any{
				"type":        "string",
				"description": "The full URL of the page to read, including http:// or https://.",
			},
			"format": map[string]any{
				"type":        "string",
				"enum":        []string{"markdown", "html", "semantic_tree", "semantic_tree_text", "structured_data", "png", "pdf"},
				"description": formatDescription,
			},
			"wait_until": map[string]any{
				"type":        "string",
				"enum":        []string{"load", "domcontentloaded", "networkidle", "networkalmostidle", "done", "settled"},
				"description": "When to capture the page. 'networkidle' (default) captures when the network goes quiet — good for most pages. 'done' waits until ALL page operations finish (slower, fullest render). 'networkalmostidle' tolerates a couple of lingering connections (keep-alive/analytics). 'load' / 'domcontentloaded' fire earliest. This is the lever for how long to wait — wait_ms is only the deadline, not a delay.",
			},
			"wait_selector": map[string]any{
				"type":        "string",
				"description": "Optional CSS selector to wait for before capturing the page. The most precise way to wait for specific client-side-rendered content — capture happens once this element appears (or wait_ms elapses).",
			},
			"wait_ms": map[string]any{
				"type":        "integer",
				"description": "Maximum time in milliseconds to wait for the wait_until / wait_selector condition before giving up and capturing whatever is there (a deadline/timeout, NOT a fixed delay — there is no fixed-sleep mode). Default 5000, max 30000. Raise it for slow pages.",
			},
			"user_agent": map[string]any{
				"type":        "string",
				"description": userAgentDescription,
			},
			"args": map[string]any{
				"type":        "array",
				"items":       map[string]any{"type": "string"},
				"description": argsDescription,
			},
		},
		"required": []string{"url"},
	},
	"requires_user_confirmation": false,
}

func handleMCPTools(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeError(w, http.StatusMethodNotAllowed, "GET required")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"tools": []any{browseToolDescriptor},
	})
}

func handleMCPInvoke(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeError(w, http.StatusMethodNotAllowed, "POST required")
		return
	}
	name := strings.TrimPrefix(r.URL.Path, "/api/v1/mcp/tools/")
	switch name {
	case "browse":
		handleBrowse(w, r)
	default:
		writeError(w, http.StatusNotFound, fmt.Sprintf("unknown tool: %s", name))
	}
}

// ---------------------------------------------------------------------------
//  Helpers
// ---------------------------------------------------------------------------

func writeJSON(w http.ResponseWriter, status int, v interface{}) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	enc := json.NewEncoder(w)
	enc.SetEscapeHTML(false) // would turn every < and > of a page into six bytes
	enc.Encode(v)
}

func writeError(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]string{"error": msg})
}
