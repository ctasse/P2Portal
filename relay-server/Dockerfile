# syntax=docker/dockerfile:1
FROM golang:1.26-alpine AS builder
WORKDIR /app
COPY . .
RUN if [ -d vendor ]; then \
        CGO_ENABLED=0 go build -mod=vendor -trimpath -ldflags="-s -w" -o relay-server .; \
    else \
        go mod download && CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o relay-server .; \
    fi

FROM alpine:3.22
RUN apk --no-cache add ca-certificates wget \
    && addgroup -S relay \
    && adduser -S -G relay relay \
    && mkdir -p /data \
    && chown relay:relay /data
COPY --from=builder /app/relay-server /usr/local/bin/relay-server
USER relay
EXPOSE 8080 9090
VOLUME ["/data"]
ENTRYPOINT ["relay-server"]
