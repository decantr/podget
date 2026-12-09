# Cross-compiles on the build machine's own arch; the Go toolchain crashes under emulation
FROM --platform=$BUILDPLATFORM golang:1.27-alpine AS build
ARG TARGETOS TARGETARCH VERSION=dev
WORKDIR /src
COPY . .
RUN --mount=type=cache,target=/root/.cache/go-build \
	CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH go build -trimpath -ldflags "-s -w -X main.version=$VERSION" -o /podget ./cmd/podget

FROM alpine:3
ARG TARGETARCH
# yt-dlp needs a JavaScript runtime for YouTube; Alpine's nodejs is the one that runs on musl
RUN apk add --no-cache ca-certificates ffmpeg nodejs \
	&& adduser -D -u 1000 podget \
	&& install -d -o podget -g podget /data /media \
	&& case "$TARGETARCH" in arm64) asset=yt-dlp_musllinux_aarch64 ;; *) asset=yt-dlp_musllinux ;; esac \
	&& cd /tmp \
	&& wget -q "https://github.com/yt-dlp/yt-dlp/releases/latest/download/$asset" \
		"https://github.com/yt-dlp/yt-dlp/releases/latest/download/SHA2-256SUMS" \
	&& grep " $asset\$" SHA2-256SUMS | sha256sum -c - \
	&& install -m 755 -o podget "$asset" /usr/local/bin/yt-dlp \
	&& rm "$asset" SHA2-256SUMS \
	&& printf -- '--js-runtimes node\n' > /etc/yt-dlp.conf
COPY --from=build /podget /usr/local/bin/podget
USER podget
ENV PODGET_LISTEN=0.0.0.0:8080 PODGET_DATA=/data PODGET_MEDIA=/media
VOLUME /data /media
EXPOSE 8080
HEALTHCHECK --start-period=10s --start-interval=1s CMD ["podget", "-healthcheck"]
ENTRYPOINT ["podget"]
