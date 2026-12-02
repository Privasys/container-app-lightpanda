# Copyright (c) Privasys. All rights reserved.
# Licensed under the GNU Affero General Public License v3.0. See LICENSE file for details.

# Stage 1: Build the Go API wrapper
FROM golang:1.23-bookworm AS builder
WORKDIR /build
COPY go.mod ./
COPY main.go args.go browser.go ./
RUN CGO_ENABLED=0 GOOS=linux go build -trimpath -ldflags="-s -w" -o /lightpanda-api .

# Stage 2: Final image with Lightpanda + API wrapper
# Lightpanda 1.0.6 (latest stable, 2026-11-27). Pinned by digest for reproducible
# builds; bump the tag and digest together, deliberately. Do not use the "latest"
# tag: upstream also moves it to release candidates.
FROM lightpanda/browser:1.0.6@sha256:5155055fcc17f274052b39b434eb34857fb6874bc5883ddce229168becbb0910 AS lightpanda

FROM debian:stable-slim

RUN apt-get update -yq && \
    apt-get install -yq --no-install-recommends tini ca-certificates && \
    rm -rf /var/lib/apt/lists/*

# Copy Lightpanda browser binary
COPY --from=lightpanda /bin/lightpanda /bin/lightpanda

# Copy the Go API wrapper
COPY --from=builder /lightpanda-api /bin/lightpanda-api

# No EXPOSE: the app binds the platform-injected $PORT. Under host networking
# EXPOSE is a no-op anyway, and there is no fixed port to advertise.

ENTRYPOINT ["/usr/bin/tini", "--"]
CMD ["/bin/lightpanda-api"]
