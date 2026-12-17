#syntax=docker/dockerfile:1

FROM golang:1.27.5-alpine AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 GOOS=linux go build -trimpath -ldflags="-s -w" -o /out/api ./cmd/api

FROM alpine:3.21
RUN apk add --no-cache ca-certificates tzdata \
    && addgroup -S maybooth \
    && adduser -S -G maybooth maybooth \
    && mkdir -p /var/lib/maybooth/room-media \
    && chown -R maybooth:maybooth /var/lib/maybooth
COPY --from=build /out/api /usr/local/bin/maybooth-api
USER maybooth
EXPOSE 8080
HEALTHCHECK --interval=30s --timeout=3s --start-period=5s --retries=3 \
  CMD wget -q -O - http://127.0.0.1:8080/healthz >/dev/null || exit 1
ENTRYPOINT ["/usr/local/bin/maybooth-api"]
