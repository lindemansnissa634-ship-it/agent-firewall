# syntax=docker/dockerfile:1
FROM golang:1.22-alpine AS builder

WORKDIR /build

# Cache dependencies
COPY go.mod go.sum ./
RUN go mod download

# Build
COPY . .
RUN CGO_ENABLED=0 GOOS=linux go build -ldflags="-s -w" -o agent-firewall ./cmd/agent-firewall

# Final image
FROM scratch

COPY --from=builder /etc/ssl/certs/ca-certificates.crt /etc/ssl/certs/
COPY --from=builder /build/agent-firewall /agent-firewall

EXPOSE 8080 9090

ENTRYPOINT ["/agent-firewall"]
