# syntax=docker/dockerfile:1
# ---- build stage ----
FROM golang:1.25-alpine AS build
WORKDIR /src
RUN apk add --no-cache ca-certificates tzdata
COPY go.mod go.sum ./
RUN go mod download
COPY . .
ARG VERSION=1.0.44
RUN CGO_ENABLED=0 GOOS=linux go build -trimpath \
      -ldflags "-s -w -X fnososs/internal/version.Version=${VERSION}" \
      -o /out/fnososs ./cmd/ossd

# ---- runtime stage ----
FROM alpine:3.22
RUN apk add --no-cache ca-certificates tzdata wget \
 && addgroup -g 1000 -S fnososs \
 && adduser -u 1000 -S -G fnososs -h /app fnososs
WORKDIR /app
COPY --from=build /out/fnososs /app/fnososs
ENV OSS_DATA_DIR=/data \
    OSS_ADMIN_LISTEN=0.0.0.0:9101 \
    OSS_GATEWAY_PREFIX=/ \
    TZ=Asia/Shanghai
RUN mkdir -p /data && chown -R fnososs:fnososs /data /app
USER fnososs
VOLUME ["/data"]
EXPOSE 9100 9101 9102 9121 9122 9180 9190
HEALTHCHECK --interval=30s --timeout=5s --start-period=10s --retries=3 \
  CMD wget -qO- http://127.0.0.1:9101/healthz >/dev/null || exit 1
ENTRYPOINT ["/app/fnososs"]
