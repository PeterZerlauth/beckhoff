# Build stage: compile the demo (router + symbolic server) statically.
# Built with the minimum supported Go version to keep the floor honest.
FROM golang:1.26-alpine AS build

WORKDIR /src

# Cache dependencies first.
COPY go.mod ./
RUN go mod download

COPY . .
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /out/beckhoff-demo .

# Runtime stage: scratch is enough for the static binary — the demo needs no
# DNS (settings.json addresses are numeric) and no shell.
FROM scratch

WORKDIR /app

COPY --from=build /out/beckhoff-demo /app/beckhoff-demo
COPY settings.json /app/

# AMS/TCP router port and demo server port. The router binds loopback by
# default; run with --network host (Linux) or set ListenAddress to 0.0.0.0
# in settings.json to make the ports reachable from outside the container.
EXPOSE 48898 25000

ENTRYPOINT ["/app/beckhoff-demo"]