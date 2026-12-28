# syntax=docker/dockerfile:1

FROM oven/bun:1-alpine AS frontend

WORKDIR /src

ARG CLYP_BASE_PATH=""
ARG CLYP_DEPLOYMENT="local"
ENV NEXT_PUBLIC_CLYP_BASE_PATH=${CLYP_BASE_PATH}
ENV CLYP_DEPLOYMENT=${CLYP_DEPLOYMENT}

COPY package.json bun.lock ./
COPY frontend/package.json ./frontend/
RUN bun install --frozen-lockfile

COPY frontend/ ./frontend/
WORKDIR /src/frontend
RUN bun -e 'const fs = require("node:fs"); const path = "public/clyp-config.json"; const config = JSON.parse(fs.readFileSync(path, "utf8")); config.apiBasePath = process.env.NEXT_PUBLIC_CLYP_BASE_PATH; config.deployment = process.env.CLYP_DEPLOYMENT; fs.writeFileSync(path, `${JSON.stringify(config, null, 2)}\n`);' && \
    bun run build && chmod -R a+rX out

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
