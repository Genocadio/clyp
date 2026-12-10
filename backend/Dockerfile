# syntax=docker/dockerfile:1

FROM golang:1.27-alpine AS build

WORKDIR /src

COPY go.mod go.sum ./
RUN go mod download

COPY . .

ENV CGO_ENABLED=0
RUN go build -trimpath -ldflags="-s -w" -o /out/clyp ./cmd/clyp && \
    go build -trimpath -ldflags="-s -w" -o /out/worker ./cmd/worker && \
    mkdir -p /data && chown 65532:65532 /data

FROM gcr.io/distroless/static-debian12:nonroot

COPY --from=build /out/clyp /usr/local/bin/clyp
COPY --from=build /out/worker /usr/local/bin/worker
COPY --from=build --chown=65532:65532 /data /data

ENV CLYP_DATA_DIR=/data
ENV CLYP_HTTP_ADDR=:8080
EXPOSE 8080
VOLUME ["/data"]

ENTRYPOINT ["/usr/local/bin/clyp"]
