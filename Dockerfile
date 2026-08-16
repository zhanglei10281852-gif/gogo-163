# syntax=docker/dockerfile:1
# Build stage: cross-compiles a static binary so a single builder supports both
# amd64 and arm64 target architectures via buildx.
FROM --platform=$BUILDPLATFORM golang:1.26 AS builder
ARG TARGETOS TARGETARCH
WORKDIR /src
COPY go.mod ./
COPY . .
RUN CGO_ENABLED=0 GOOS=${TARGETOS:-linux} GOARCH=${TARGETARCH:-amd64} \
    go build -trimpath -ldflags="-s -w" -o /out/ecopatrol ./cmd/server

# Runtime stage: only the binary and the config it needs.
FROM scratch
WORKDIR /app
COPY --from=builder /out/ecopatrol /app/ecopatrol
COPY config.json /app/config.json
EXPOSE 49008
ENTRYPOINT ["/app/ecopatrol"]
