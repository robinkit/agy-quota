# 多阶段极简构建（纯 Go SQLite，零 CGO，单二进制内嵌 Web UI，非 root 最小权限运行）
FROM --platform=$BUILDPLATFORM golang:1.27-alpine AS builder

WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download

COPY . .
ARG TARGETOS=linux
ARG TARGETARCH=amd64
ARG VERSION=0.7.2
ARG COMMIT=docker
RUN CGO_ENABLED=0 GOOS=${TARGETOS} GOARCH=${TARGETARCH} go build -trimpath \
    -ldflags="-s -w -X github.com/agy-quota/agy-quota/internal/version.Version=${VERSION} -X github.com/agy-quota/agy-quota/internal/version.Commit=${COMMIT}" \
    -o /out/agy-quota ./cmd/agy-quota

FROM alpine:3.21
RUN apk add --no-cache ca-certificates tzdata \
    && adduser -D -u 10001 agy \
    && mkdir -p /data \
    && chown -R agy:agy /data

ENV TZ=Asia/Shanghai
ENV AGY_QUOTA_ADDR=0.0.0.0:8096
ENV AGY_QUOTA_DB=/data/agy-quota.db
ENV AGY_QUOTA_TRUST_PROXY=127.0.0.1,::1

COPY --from=builder --chown=agy:agy /out/agy-quota /usr/local/bin/agy-quota

USER agy
VOLUME ["/data"]
EXPOSE 8096

ENTRYPOINT ["/usr/local/bin/agy-quota"]
CMD ["serve"]
