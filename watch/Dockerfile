# Builds both binaries: chale (the MCP server) and chale-watch (the gateway bot).
# Build context is the repository root:
#   docker build -f watch/Dockerfile -t chale-watch .
FROM golang:1.27-alpine AS build
WORKDIR /src

# The MCP server — standard library only, so no module download needed.
COPY go.mod ./
COPY *.go ./
RUN CGO_ENABLED=0 go build -ldflags="-s -w" -o /out/chale .

# The gateway bot.
COPY watch/go.mod watch/go.sum ./watch/
WORKDIR /src/watch
RUN go mod download
COPY watch/*.go ./
RUN CGO_ENABLED=0 go build -ldflags="-s -w" -o /out/chale-watch .

FROM alpine:3.21
RUN apk add --no-cache ca-certificates \
 && adduser -D -H -u 10001 chale
COPY --from=build /out/chale /usr/local/bin/chale
COPY --from=build /out/chale-watch /usr/local/bin/chale-watch

# chale-watch launches chale as a subprocess; CHALE_BIN points at it.
ENV CHALE_BIN=/usr/local/bin/chale

# No inbound ports: the gateway dials out to Discord, so nothing needs exposing
# and no reverse proxy is involved.
USER chale
ENTRYPOINT ["/usr/local/bin/chale-watch"]
