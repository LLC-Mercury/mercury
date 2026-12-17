# Mercury: one static binary with the console embedded. Final image is distroless (glibc, for the managed Python).
# Build: docker buildx build -f deploy/Dockerfile --platform linux/amd64,linux/arm64 -t mercury .

FROM --platform=$BUILDPLATFORM node:24-alpine AS web
WORKDIR /src/web
COPY web/package.json web/package-lock.json ./
RUN npm ci
COPY web/ ./
RUN mkdir -p ../internal/web/dist && npm run build

FROM --platform=$BUILDPLATFORM golang:1.27-alpine AS build
ARG TARGETOS TARGETARCH VERSION=dev
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY cmd/ cmd/
COPY internal/ internal/
COPY --from=web /src/internal/web/dist/ internal/web/dist/
RUN CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH \
    go build -trimpath -ldflags "-s -w -X main.version=${VERSION}" -o /out/mercury ./cmd/mercury
# An empty data directory for the final stage: distroless has no shell to create it there.
RUN mkdir -p /out/data

# cc, not static: the managed Python (docs/python.md) is a glibc build and needs libc, libm and libstdc++ (numpy and friends).
FROM gcr.io/distroless/cc-debian12:nonroot
COPY --from=build /out/mercury /mercury
# Owned by nonroot before VOLUME: a new named volume copies this ownership, so the server can write /data.
COPY --from=build --chown=65532:65532 /out/data /data
ENV MERCURY_DATA_DIR=/data MERCURY_ADDR=:8080
VOLUME ["/data"]
EXPOSE 8080
USER nonroot:nonroot
# No shell and no curl here: the binary checks itself (GET /healthz on MERCURY_ADDR).
HEALTHCHECK --interval=15s --timeout=5s --start-period=30s --retries=3 CMD ["/mercury", "healthcheck"]
ENTRYPOINT ["/mercury"]
