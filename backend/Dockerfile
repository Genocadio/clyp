# syntax=docker/dockerfile:1

FROM oven/bun:1-alpine AS frontend

WORKDIR /src/frontend

COPY frontend/package.json frontend/bun.lock ./
RUN bun install --frozen-lockfile

COPY frontend/ ./
RUN bun run build && chmod -R a+rX out

FROM golang:1.27-alpine AS build

WORKDIR /src/backend

COPY backend/go.mod backend/go.sum ./
RUN go mod download

COPY backend/ ./

ENV CGO_ENABLED=0
RUN go build -trimpath -ldflags="-s -w" -o /out/clyp ./cmd/clyp && \
    go build -trimpath -ldflags="-s -w" -o /out/worker ./cmd/worker && \
    mkdir -p /data && chown 65532:65532 /data

FROM gcr.io/distroless/static-debian12:nonroot

COPY --from=build /out/clyp /usr/local/bin/clyp
COPY --from=build /out/worker /usr/local/bin/worker
COPY --from=build --chown=65532:65532 /data /data
COPY --from=frontend /src/frontend/out /app/web

ENV CLYP_DATA_DIR=/data
ENV CLYP_HTTP_ADDR=:8080
ENV CLYP_WEB_DIR=/app/web
EXPOSE 8080
VOLUME ["/data"]

ENTRYPOINT ["/usr/local/bin/clyp"]
