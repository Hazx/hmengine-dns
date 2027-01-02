# Copyright (c) 2026-2027 Hazx
# SPDX-License-Identifier: AGPL-3.0-only

ARG BASE_IMAGE=ubuntu:resolute-20261123
ARG VERSION=1.32-r0
FROM ${BASE_IMAGE} AS build
RUN --mount=type=bind,source=apt-mirror.sh,target=/tmp/apt-mirror.sh \
    sh /tmp/apt-mirror.sh \
    && apt-get update -o APT::Update::Error-Mode=any \
    && apt-get install -y --no-install-recommends golang-go ca-certificates \
    && rm -rf /var/lib/apt/lists/*
WORKDIR /src
COPY go.mod go.sum ./
ARG GOPROXY=https://mirrors.aliyun.com/goproxy
ENV GOSUMDB="sum.golang.org ${GOPROXY}/sumdb/sum.golang.org" \
    GOTOOLCHAIN=local CGO_ENABLED=0
RUN go mod download
COPY . .
ARG VERSION
ARG REVISION
ARG SOURCE_DIGEST
ARG SOURCE_ARCHIVE
ARG SOURCE_URL
ARG BUILD_TIME
RUN go build -trimpath -ldflags="-s -w -X main.Version=${VERSION} -X main.Revision=${REVISION} \
    -X main.SourceDigest=${SOURCE_DIGEST} -X main.SourceArchive=${SOURCE_ARCHIVE} \
    -X main.SourceURL=${SOURCE_URL} -X main.BuildTime=${BUILD_TIME}" \
    -o /out/hmengine-dns-backend . \
    && /out/hmengine-dns-backend -build-info > /out/BUILD-INFO.json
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
ARG REVISION
ARG SOURCE_DIGEST
ARG SOURCE_URL
ARG BUILD_TIME
LABEL org.opencontainers.image.title="HMengine-DNS Backend" \
    org.opencontainers.image.description="HMengine-DNS Backend Service" \
    org.opencontainers.image.version="${VERSION}" \
    org.opencontainers.image.licenses="AGPL-3.0-only AND Apache-2.0 AND BSD-3-Clause AND MIT AND MPL-2.0" \
    io.hmengine.dns.license-scope="Application and primary Go module licenses" \
    io.hmengine.dns.notices="/usr/share/doc/hmengine-dns/THIRD-PARTY-NOTICES.md" \
    org.opencontainers.image.authors="Hazx" \
    org.opencontainers.image.url="https://github.com/Hazx/hmengine-dns" \
    org.opencontainers.image.source="${SOURCE_URL:-https://github.com/Hazx/hmengine-dns}" \
    org.opencontainers.image.revision="${REVISION}" \
    org.opencontainers.image.created="${BUILD_TIME}" \
    io.hmengine.dns.component="backend" \
    io.hmengine.dns.project-license="AGPL-3.0-only" \
    io.hmengine.dns.copyright="Copyright (c) 2026-2027 Hazx" \
    io.hmengine.dns.source-digest="${SOURCE_DIGEST}"
COPY --from=build /src/LICENSE /src/COPYRIGHT /src/LICENSING.md /src/THIRD-PARTY-NOTICES.md /out/BUILD-INFO.json /usr/share/doc/hmengine-dns/
COPY --from=build /src/licenses/ /usr/share/doc/hmengine-dns/licenses/
COPY --from=build /out/hmengine-dns-backend /usr/local/bin/hmengine-dns-backend
EXPOSE 5353/tcp 5353/udp 8053/tcp 8750/tcp
VOLUME ["/var/lib/hmengine-dns"]
ENTRYPOINT ["/usr/local/bin/hmengine-dns-backend"]
CMD ["-config", "/etc/hmengine-dns/config.yaml"]
