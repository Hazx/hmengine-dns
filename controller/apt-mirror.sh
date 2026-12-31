#!/bin/sh
# Copyright (c) 2026-2027 Hazx
# SPDX-License-Identifier: AGPL-3.0-only

set -eu

. /etc/os-release
if [ "${ID:-}" != ubuntu ] || [ -z "${VERSION_CODENAME:-}" ]; then
    echo '[ERROR] APT 镜像配置需要带发行代号的 Ubuntu 基础镜像。' >&2
    exit 1
fi

case "$(dpkg --print-architecture)" in
    amd64) mirror=http://mirrors.tuna.tsinghua.edu.cn/ubuntu/ ;;
    arm64) mirror=http://mirrors.tuna.tsinghua.edu.cn/ubuntu-ports/ ;;
    *) echo '[ERROR] APT 镜像仅支持 amd64 和 arm64。' >&2; exit 1 ;;
esac

# 统一软件源，保留 Ubuntu 官方签名校验。
mkdir -p /etc/apt/sources.list.d
rm -f /etc/apt/sources.list
find /etc/apt/sources.list.d -maxdepth 1 -type f \( -name '*.list' -o -name '*.sources' \) -delete
cat > /etc/apt/sources.list.d/ubuntu.sources <<EOF
Types: deb
URIs: ${mirror}
Suites: ${VERSION_CODENAME} ${VERSION_CODENAME}-updates ${VERSION_CODENAME}-backports ${VERSION_CODENAME}-security
Components: main restricted universe multiverse
Signed-By: /usr/share/keyrings/ubuntu-archive-keyring.gpg
EOF
