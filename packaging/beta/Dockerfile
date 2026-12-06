# syntax=docker/dockerfile:1
# Beta image: a developer-profile switch that checks no license. It is the
# developer profile on purpose: a
# friendly tester's private switch keeps transcripts and contact notes on
# their own computer, so the kit's watching tools work (/service reports
# developmentTracing). Cross-compiles on the build platform for each target.
FROM --platform=$BUILDPLATFORM golang:1.27.4-bookworm AS build
ARG TARGETOS TARGETARCH
ARG VERSION
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY cmd/ cmd/
COPY internal/ internal/
COPY skills/vphone/ skills/vphone/
RUN export CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH \
 && go build -trimpath -o /out/5xb ./cmd/5xb \
 && go build -trimpath -o /out/5xb-mcp ./cmd/5xb-mcp \
 && go build -trimpath -o /out/5xb-account ./cmd/5xb-account \
 && go build -trimpath -o /out/5xb-admin ./cmd/5xb-admin \
 && go build -trimpath -o /out/5xb-cdr ./cmd/5xb-cdr

FROM debian:bookworm-slim
ARG VERSION
LABEL org.opencontainers.image.title="5XB beta" org.opencontainers.image.version="$VERSION"
RUN apt-get update && apt-get install -y --no-install-recommends ca-certificates curl \
 && rm -rf /var/lib/apt/lists/* \
 && mkdir -p /data /state /account && chown 10001:10001 /data /state /account
COPY --from=build /out/ /usr/local/bin/
COPY THIRD-PARTY-NOTICES.txt /usr/share/doc/5xb/
COPY packaging/beta/kit/config/5xb.json /etc/5xb/config.json
USER 10001:10001
WORKDIR /data
CMD ["5xb", "-config", "/etc/5xb/config.json", "-verbose=false"]
