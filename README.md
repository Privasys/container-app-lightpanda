# container-app-lightpanda

A Privasys container app that wraps the [Lightpanda](https://lightpanda.io) headless browser as an AI tool (MCP server).

## Overview

This container exposes the Lightpanda headless browser as MCP-compatible AI tools that can be deployed to Enclave OS Virtual (TDX) enclaves. AI agents can discover and invoke these tools through the Privasys platform with full hardware attestation.

## Tools

| Tool | Description | Endpoint |
|------|-------------|----------|
| `browse` | Fetch a web page and return its content as markdown or HTML | `POST /browse` |

### `browse`

Fetches a web page using Lightpanda's headless browser engine and returns the content in the requested format.

**Request:**
```json
{
  "url": "https://example.com",
  "format": "markdown"
}
```

**Response:**
```json
{
  "url": "https://example.com",
  "format": "markdown",
  "content": "# Example Domain\n\nThis domain is for use in illustrative examples..."
}
```

**Parameters:**
- `url` (string, required) — The URL to fetch. Must start with `http://` or `https://`.
- `format` (string, optional): `"markdown"` (default), `"html"`, `"structured_data"`, `"semantic_tree"`, `"semantic_tree_text"`, `"png"` or `"pdf"` (the last two as base64).
- `wait_until`, `wait_selector`, `wait_ms` (optional): when to capture the page. See `privasys.json`.
- `user_agent` (string, optional): replaces the browser's own `User-Agent`. Lightpanda refuses any value containing `Mozilla`.
- `args` (list of strings, optional): more `lightpanda fetch` options, one element per word:

```json
{
  "url": "https://example.com",
  "args": ["--strip-mode", "clutter", "--http-header", "Accept-Language: fr"]
}
```

Only the options listed in `args.go` are accepted. Options that name a file, weaken TLS or use a proxy are refused. `--inject-script`, `--wait-script`, `--with-frames` and `--markdown-alternate` are refused while the owner restricts the allowed domains. A header set with `--http-header` goes to every host the page contacts, so do not put credentials in it.

No page can connect to the app itself or to anything on the container's own network, which includes the enclave manager's gateway address. Other private networks can be read, except in a request that uses `--http-header`, `--inject-script` or `--wait-script`.

At most 16 pages are read at once (2 for `png`, `pdf` and `semantic_tree`); beyond that a request waits up to 10 seconds, then gets a 503. A result over 32 MB is an error.

## Container MCP Manifest

The `privasys.json` file declares the available AI tools following the Privasys container MCP standard. This manifest is provided when creating the app on the platform and enables:

- **AI Tools (MCP)** — AI agents discover and invoke tools via the MCP protocol
- **API Testing** — Developers can test tools directly from the developer portal

## Building

```bash
docker build -t container-app-lightpanda .
```

## Running Locally

```bash
docker run -e PORT=8000 -p 8000:8000 container-app-lightpanda
```

Test the browse tool:
```bash
curl -X POST http://localhost:8000/browse \
  -H "Content-Type: application/json" \
  -d '{"url": "https://example.com", "format": "markdown"}'
```

## Deploying to Privasys

1. Push the Docker image to a registry
2. Create a container app on the platform with the `privasys.json` manifest
3. Deploy to a TDX enclave

## License

AGPL-3.0 — See [LICENSE](LICENSE) for details.
