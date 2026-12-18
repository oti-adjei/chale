# Builds both binaries into a scratch image: no distro, no shell, no package
# manager — just two static binaries, a CA bundle and a passwd entry.
#
#   docker build -f watch/Dockerfile -t chale-watch .
#
# Build context is the repository root.
FROM golang:1.27-alpine AS build
WORKDIR /src

# The MCP server — standard library only, so nothing to download.
COPY go.mod ./
COPY *.go ./
RUN CGO_ENABLED=0 go build -ldflags="-s -w" -o /out/chale .

# The gateway bot.
COPY watch/go.mod watch/go.sum ./watch/
WORKDIR /src/watch
RUN go mod download
COPY watch/*.go ./
RUN CGO_ENABLED=0 go build -ldflags="-s -w" -o /out/chale-watch .

# Everything the final image needs, assembled here so scratch stays empty.
RUN apk add --no-cache ca-certificates \
 && echo 'chale:x:10001:10001::/nonexistent:/sbin/nologin' > /out/passwd \
 && echo 'chale:x:10001:' > /out/group

# ---------------------------------------------------------------------------
# A distro adds about 21MB for a process that needs none of it: chale makes
# HTTPS calls and nothing else. scratch keeps the image to the binaries plus a
# CA bundle. The cost is no shell, so `docker exec` cannot be used to poke
# around — debug with `docker logs`, or build the build stage as the target.
# ---------------------------------------------------------------------------
FROM scratch

# TLS verification needs the CA bundle; without it every HTTPS call fails.
COPY --from=build /etc/ssl/certs/ca-certificates.crt /etc/ssl/certs/
COPY --from=build /out/passwd /etc/passwd
COPY --from=build /out/group /etc/group
COPY --from=build /out/chale /usr/local/bin/chale
COPY --from=build /out/chale-watch /usr/local/bin/chale-watch

# chale-watch launches chale as a subprocess; CHALE_BIN points at it.
ENV CHALE_BIN=/usr/local/bin/chale

# No inbound ports: the gateway dials out to Discord, so nothing is exposed and
# no reverse proxy is involved.
USER 10001:10001
ENTRYPOINT ["/usr/local/bin/chale-watch"]
