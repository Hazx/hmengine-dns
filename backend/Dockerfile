ARG BASE_IMAGE=ubuntu:resolute-20261123
ARG VERSION=1.0-r0
FROM ${BASE_IMAGE} AS build
RUN apt-get update && apt-get install -y --no-install-recommends golang-go ca-certificates && rm -rf /var/lib/apt/lists/*
WORKDIR /src
COPY go.mod go.sum ./
ENV GOPROXY=https://proxy.golang.org,direct GOSUMDB=sum.golang.org CGO_ENABLED=0
RUN go mod download
COPY . .
ARG VERSION
RUN go build -trimpath -ldflags="-s -w -X main.Version=${VERSION}" -o /out/hmengine-dns-backend  .
FROM ${BASE_IMAGE}
RUN apt-get update && apt-get install -y --no-install-recommends ca-certificates tzdata && rm -rf /var/lib/apt/lists/*
ARG VERSION
LABEL org.opencontainers.image.title="HMengine-DNS backend" org.opencontainers.image.version="${VERSION}"
COPY --from=build /out/hmengine-dns-backend /usr/local/bin/hmengine-dns-backend
EXPOSE 5353/tcp 5353/udp 8053/tcp 8750/tcp
VOLUME ["/var/lib/hmengine-dns"]
ENTRYPOINT ["/usr/local/bin/hmengine-dns-backend"]
CMD ["-config", "/etc/hmengine-dns/config.yaml"]
