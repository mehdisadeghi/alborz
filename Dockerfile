# The binary is cross-compiled on the build machine for the target, so
# only the small runtime stage runs under emulation.
FROM --platform=$BUILDPLATFORM golang:1.27-alpine@sha256:116c17d8c68fa18fe4d06e6701246279c4640780f2b45d91282fa33b3bc8e3b1 AS build
ARG TARGETOS TARGETARCH TARGETVARIANT
ARG GO_BUILD_TAGS=""
# The go tool reads the version from the checkout, through git.
RUN apk add --no-cache git
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH GOARM=${TARGETVARIANT#v} \
	go build -tags "$GO_BUILD_TAGS" -trimpath -ldflags "-s -w" -o /alborz ./cmd/alborz

FROM alpine:3@sha256:69447917796609cfd4bc55d0e4989e311549510ca3c5ee4eb768e25dce5f78bc
# Calendars name their zones; Alpine ships none.
RUN apk add --no-cache tzdata \
	&& adduser -D -H -u 10001 alborz \
	&& mkdir /data /cache \
	&& chown alborz /data /cache
COPY --from=build /alborz /usr/local/bin/alborz
USER alborz
EXPOSE 1323
# Keep both configuration (including the generated key) and data in the volume.
ENV XDG_CACHE_HOME=/cache LBRZ_CONFIG=/data/config.toml
ENTRYPOINT ["alborz", "-data-dir", "/data"]
