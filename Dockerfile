# syntax=docker/dockerfile:1
# One static binary per architecture, cross-compiled on the build host.
FROM --platform=$BUILDPLATFORM golang:1.27.5-alpine AS build
RUN apk add --no-cache ca-certificates tzdata
WORKDIR /src
COPY src/go.mod src/go.sum ./
COPY src/third_party ./third_party
RUN go mod download
COPY src ./
ARG VERSION=dev COMMIT=unknown TARGETOS TARGETARCH TARGETVARIANT
RUN CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH GOARM=${TARGETVARIANT#v} \
    go build -tags http2legacy -trimpath -ldflags "-s -w -X main.version=${VERSION} -X main.commit=${COMMIT}" -o /out/openplayx-connector .

# Jellyfin, which the Connector can install, draws text with fontconfig. The
# packages of the target architecture are unpacked, not run.
FROM --platform=$BUILDPLATFORM debian:trixie-slim AS libraries
ARG TARGETARCH TARGETVARIANT
RUN set -eu; \
    case "$TARGETARCH$TARGETVARIANT" in \
      386) arch=i386 ;; armv7) arch=armhf ;; arm64*) arch=arm64 ;; amd64*) arch=amd64 ;; *) arch= ;; \
    esac; \
    mkdir -p /out /tmp/packages; cd /tmp/packages; \
    [ -n "$arch" ] || exit 0; \
    dpkg --add-architecture "$arch"; apt-get update -qq; \
    apt-get download "libfontconfig1:$arch" "libfreetype6:$arch" "libpng16-16t64:$arch" "libbrotli1:$arch" "libexpat1:$arch" "fontconfig-config" "fonts-dejavu-core"; \
    for package in *.deb; do dpkg-deb --extract "$package" /out; done; \
    rm -rf /out/usr/share/doc /out/usr/share/bug /out/usr/share/lintian

# Only COPY below: no foreign-architecture command runs, so no emulator is needed.
FROM debian:trixie-slim
COPY --from=libraries /out/ /
COPY --from=build /etc/ssl/certs/ca-certificates.crt /etc/ssl/certs/ca-certificates.crt
COPY --from=build /usr/share/zoneinfo /usr/share/zoneinfo
COPY --from=build /out/openplayx-connector /usr/local/bin/openplayx-connector
COPY COPYING /usr/share/licenses/openplayx-connector/COPYING
ENV OPENPLAYX_CONNECTOR_PLATFORM=1 OPENPLAYX_CONNECTOR_CONFIG_DIR=/data
VOLUME ["/data"]
EXPOSE 9080
HEALTHCHECK --interval=30s --timeout=5s --start-period=15s CMD ["openplayx-connector", "healthcheck"]
# Starts as root only to hand /data to PUID:PGID, then drops root for good.
ENTRYPOINT ["openplayx-connector", "container"]
