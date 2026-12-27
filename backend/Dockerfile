# Copyright (c) 2026 Hazx
# SPDX-License-Identifier: AGPL-3.0-only

ARG BASE_IMAGE=ubuntu:resolute-20261123
ARG VERSION=1.11-r1
FROM ${BASE_IMAGE} AS build
RUN --mount=type=bind,source=apt-mirror.sh,target=/tmp/apt-mirror.sh \
    sh /tmp/apt-mirror.sh \
    && apt-get update -o APT::Update::Error-Mode=any \
    && apt-get install -y --no-install-recommends golang-go ca-certificates \
    && rm -rf /var/lib/apt/lists/*
WORKDIR /src
COPY go.mod go.sum ./
ENV GOPROXY=https://goproxy.cn \
    GOSUMDB="sum.golang.org https://goproxy.cn/sumdb/sum.golang.org" \
    GOTOOLCHAIN=local CGO_ENABLED=0
RUN go mod download
COPY . .
ARG VERSION
RUN go build -trimpath -ldflags="-s -w -X main.Version=${VERSION}" -o /out/hmengine-dns-backend  .
FROM ${BASE_IMAGE}
ENV TZ=Asia/Shanghai
RUN --mount=type=bind,source=apt-mirror.sh,target=/tmp/apt-mirror.sh \
    sh /tmp/apt-mirror.sh \
    && apt-get update -o APT::Update::Error-Mode=any \
    && DEBIAN_FRONTEND=noninteractive apt-get install -y --no-install-recommends ca-certificates tzdata \
    && ln -snf /usr/share/zoneinfo/Asia/Shanghai /etc/localtime \
    && echo Asia/Shanghai > /etc/timezone \
    && rm -rf /var/lib/apt/lists/*
ARG VERSION
LABEL org.opencontainers.image.title="HMengine-DNS backend" org.opencontainers.image.version="${VERSION}"
COPY --from=build /out/hmengine-dns-backend /usr/local/bin/hmengine-dns-backend
EXPOSE 5353/tcp 5353/udp 8053/tcp 8750/tcp
VOLUME ["/var/lib/hmengine-dns"]
ENTRYPOINT ["/usr/local/bin/hmengine-dns-backend"]
CMD ["-config", "/etc/hmengine-dns/config.yaml"]
