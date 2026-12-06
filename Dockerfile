# syntax=docker/dockerfile:1
FROM golang:1.27.4-bookworm AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY cmd/ cmd/
COPY internal/ internal/
COPY skills/vphone/ skills/vphone/
RUN CGO_ENABLED=0 go build -trimpath -o /out/5xb ./cmd/5xb \
 && CGO_ENABLED=0 go build -trimpath -o /out/5xb-mcp ./cmd/5xb-mcp \
 && CGO_ENABLED=0 go build -trimpath -o /out/5xb-account ./cmd/5xb-account \
 && CGO_ENABLED=0 go build -trimpath -o /out/5xb-admin ./cmd/5xb-admin \
 && CGO_ENABLED=0 go build -trimpath -o /out/5xb-cdr ./cmd/5xb-cdr

FROM debian:bookworm-slim
RUN apt-get update && apt-get install -y --no-install-recommends ca-certificates curl \
 && rm -rf /var/lib/apt/lists/* \
 && mkdir -p /data /state /account && chown 10001:10001 /data /state /account
COPY --from=build /out/ /usr/local/bin/
COPY THIRD-PARTY-NOTICES.txt /usr/share/doc/5xb/
COPY configs/docker-5xb.json /etc/5xb/config.json
USER 10001:10001
WORKDIR /data
CMD ["5xb", "-config", "/etc/5xb/config.json", "-verbose=false"]
