# syntax=docker/dockerfile:1

# --- Builder Stage ---
FROM golang:1.22-alpine AS builder

RUN apk add --no-cache gcc musl-dev ca-certificates

WORKDIR /src

# Allow Go toolchain auto-upgrade if go.mod/dependencies require a newer Go version
ENV GOTOOLCHAIN=auto
ENV CGO_ENABLED=1

COPY go.mod go.sum ./
RUN go mod download

COPY . .
RUN CGO_ENABLED=1 GOOS=linux go build -ldflags="-s -w" -o /app/bot ./cmd/bot

# --- Runtime Stage ---
FROM alpine:latest

RUN apk add --no-cache ca-certificates tzdata

WORKDIR /app

COPY --from=builder /app/bot /app/bot
RUN mkdir -p /app/data /app/assets

EXPOSE 8080

ENTRYPOINT ["/app/bot"]
