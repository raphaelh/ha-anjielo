# The Supervisor (and the CI) pass BUILD_ARCH (aarch64 / amd64) and
# BUILD_VERSION; the base image is chosen here from BUILD_ARCH.
ARG BUILD_ARCH=amd64

# Static Go binary, cross-compiled on the build machine (no emulation), from the
# sources copied into bridge/ (the release workflow puts them there).
FROM --platform=$BUILDPLATFORM golang:1.26-alpine AS build
ARG TARGETOS TARGETARCH
WORKDIR /src
COPY bridge/go.mod bridge/go.sum ./
COPY bridge/tuya-lan/go.mod bridge/tuya-lan/go.sum ./tuya-lan/
RUN go mod download
COPY bridge/ ./
ARG BUILD_VERSION=dev
RUN CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH go build -trimpath \
      -ldflags "-s -w -X main.version=${BUILD_VERSION}" \
      -o /anjielo ./cmd/anjielo

FROM ghcr.io/home-assistant/${BUILD_ARCH}-base:3.22
# ffmpeg: photos on doorbell / motion / alert events.
RUN apk add --no-cache ffmpeg
COPY --from=build /anjielo /usr/bin/anjielo
COPY run.sh healthcheck.sh /
RUN chmod a+x /run.sh /healthcheck.sh
# The Supervisor's watchdog restarts the add-on when this check keeps failing.
HEALTHCHECK --interval=30s --timeout=5s --start-period=60s --retries=3 CMD ["/healthcheck.sh"]
CMD ["/run.sh"]
