# =============================================================================
# Build Stage - Compile Go binary
# =============================================================================
# hadolint ignore=DL3007
FROM casjaysdev/go:latest AS builder

# hadolint ignore=DL3018
RUN apk add --no-cache git bash

ARG TARGETARCH
ARG VERSION=devel
ARG BUILD_EPOCH
ARG COMMIT_ID
ARG OFFICIAL_SITE

WORKDIR /app

# Copy go.mod first for layer caching
COPY go.mod go.sum ./
RUN go mod download

# Copy source and build
COPY . .
RUN CGO_ENABLED=0 GOOS=linux GOARCH=${TARGETARCH} go build -buildvcs=false -trimpath \
    -ldflags "-s -w -X 'main.Version=${VERSION}' -X 'main.CommitID=${COMMIT_ID}' -X 'main.BuildEpoch=${BUILD_EPOCH}' -X 'main.OfficialSite=${OFFICIAL_SITE}'" \
    -o /app/binary/timezones ./src

# =============================================================================
# Runtime Stage - Minimal Alpine image
# =============================================================================
# hadolint ignore=DL3007
FROM alpine:latest

# ARGs for build-time values (set by docker build --build-arg)
ARG VERSION=devel
ARG BUILD_DATE
ARG BUILD_EPOCH
ARG COMMIT_ID
ARG LICENSE=MIT

# Install required packages including Tor
# hadolint ignore=DL3018
RUN apk upgrade --no-cache && apk add --no-cache \
    git \
    curl \
    bash \
    tini \
    tor \
    i2pd \
    tzdata \
    ca-certificates

# Create directories with proper structure
# Copy binary from builder stage (multi-stage build)
COPY --from=builder /app/binary/timezones /usr/local/bin/timezones

# Copy entrypoint script from ./docker/rootfs/
COPY docker/rootfs/ /

# Copy Dockerfile to image (for reference and backup)
COPY docker/Dockerfile /root/Dockerfile

# Make all binaries/scripts in /usr/local/bin executable (755)
RUN chmod 755 /usr/local/bin/*

# Set environment. Production mode is the binary default.
ENV TZ=America/New_York \
    DATABASE_DIR=/data/db/sqlite

# Expose internal port (always 80)
EXPOSE 80

# Stop signal for graceful shutdown
STOPSIGNAL SIGRTMIN+3

# Check the application's HTTP health endpoint.
HEALTHCHECK --start-period=10m --interval=5m --timeout=15s --retries=3 \
    CMD ["/usr/local/bin/timezones", "--status"]

# Use tini as init with signal propagation
# -p SIGTERM: propagate SIGTERM to child processes
ENTRYPOINT [ "tini", "-p", "SIGTERM", "--", "/usr/local/bin/entrypoint.sh" ]
