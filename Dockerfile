# Build with BuildKit (Docker Engine 23+).
ARG IMAGE_REGISTRY=docker.io/library
ARG GO_VERSION=1
ARG NODE_VERSION=24
ARG ALPINE_VERSION=3

FROM ${IMAGE_REGISTRY}/node:${NODE_VERSION}-alpine AS frontend
WORKDIR /src/web
COPY web/package.json web/package-lock.json ./
RUN --mount=type=cache,target=/root/.npm npm ci
COPY web/ ./
RUN npm run build

FROM ${IMAGE_REGISTRY}/golang:${GO_VERSION}-alpine AS backend
WORKDIR /src
COPY go.mod go.sum ./
RUN --mount=type=cache,target=/go/pkg/mod go mod download
COPY cmd/ ./cmd/
COPY internal/ ./internal/
RUN --mount=type=cache,target=/go/pkg/mod \
    --mount=type=cache,target=/root/.cache/go-build \
    CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /out/reebot ./cmd/bot && \
    CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /out/datactl ./cmd/datactl

FROM ${IMAGE_REGISTRY}/alpine:${ALPINE_VERSION} AS runtime
RUN apk add --no-cache ca-certificates tzdata su-exec \
    && addgroup -g 10001 reescape \
    && adduser -D -H -u 10001 -G reescape reescape \
    && mkdir -p /app/config /app/data \
    && chown reescape:reescape /app/config /app/data
WORKDIR /app
COPY --from=backend /out/reebot /out/datactl /usr/local/bin/
COPY --from=frontend /src/web/dist/ ./web/dist/
COPY deploy/defaults/ /usr/local/share/reescape/
COPY config/ai_profiles.example.json /usr/local/share/reescape/ai_profiles.json
COPY --chmod=755 deploy/docker-entrypoint.sh /usr/local/bin/docker-entrypoint.sh
ENV ENV_FILE=/app/config/runtime.env \
    ADMIN_LISTEN_HOST=0.0.0.0 \
    HttpPort=8088 \
    TZ=Asia/Shanghai
EXPOSE 8088
STOPSIGNAL SIGTERM
HEALTHCHECK --interval=30s --timeout=5s --start-period=20s --retries=3 \
    CMD wget -q -T 3 -O /dev/null http://127.0.0.1:8088/healthz || exit 1
ENTRYPOINT ["/usr/local/bin/docker-entrypoint.sh"]
CMD ["bot"]
