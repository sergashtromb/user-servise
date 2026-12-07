# syntax=docker/dockerfile:1
FROM golang:1.27-alpine AS builder

RUN apk add --no-cache git

WORKDIR /src

COPY go.mod go.sum ./

RUN --mount=type=cache,target=/go/pkg/mod go mod download

COPY . . 

RUN --mount=type=cache,target=/root/.cache/go-build CGO_ENABLED=0 GOOS=linux go build -ldflags="-s -w" -o /out/user-service . \
  && CGO_ENABLED=0 GOOS=linux go build -ldflags="-s -w" -o /out/migrate ./cmd/migrate 

FROM alpine:3.19

RUN apk add --no-cache ca-certificates && adduser -D -u 1000 appuser

WORKDIR /app

COPY --chown=appuser:appuser --from=builder /out/user-service /app/user-service
COPY --chown=appuser:appuser --from=builder /out/migrate /app/migrate
# hadolint ignore=DL3066
USER appuser

ENV PORT=8080 \
    LOG_LEVEL=error \
    SET_PORT=6060 \
    DB_USER=user \
    DB_PASS=123 \
    DB_HOST=1.1.1.1 \
    DB_PORT=6936 \
    DB_NAME=user-service \
    DB_MAX_CONN=15 \
    DB_MIN_CONN=3 \
    RD_PORT=3458 \
    RD_HOST=1.1.1.1 \
    RD_PASS=123 \
    RD_DB_NUM=0 \
    TK_ACCESS='wbOVF8dqPOhC/02nRYGSWihYzibOT6FkJDLXxha9Yow=' \
    TK_REFRESH='4/GD3351RJHG2tbflXm+ndyLSjDbkb4Fajbz75Tr0Rg=' \
    TK_ACCESS_LIFE_TIME=15 \
    TK_REFRESH_LIFE_TIME=10080

EXPOSE 8080 6060

ENTRYPOINT ["/app/user-service"]