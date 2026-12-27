#!/bin/bash
# Copyright (c) 2026 Hazx
# SPDX-License-Identifier: AGPL-3.0-only

set -euo pipefail

# 镜像路径和 tag 配置；版本仅在用户明确要求时更新。
component=controller
IMAGE_PATH=${IMAGE_PATH:-hazx/hmengine-dns}
IMAGE_TAG=${IMAGE_TAG:-controller-1.24-r3}
BASE_IMAGE=${BASE_IMAGE:-ubuntu:resolute-20261123}
project_dir=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd -P)
OUTPUT_DIR=${OUTPUT_DIR:-${project_dir}/output}

die() { echo "[ERROR] $*" >&2; exit 1; }
split_image() {
    [[ $1 == *:* ]] || die "完整镜像引用必须包含组件版本 tag"
    IMAGE_PATH=${1%:*}
    IMAGE_TAG=${1##*:}
}
if [[ -n ${IMAGE_REF-} ]]; then split_image "$IMAGE_REF"; fi
while (($#)); do
    case "$1" in
        --base-image|--image|--image-path|--image-tag|--output)
            (($# >= 2)) || die "参数 $1 缺少值"
            case "$1" in
                --base-image) BASE_IMAGE=$2;;
                --image) split_image "$2";;
                --image-path) IMAGE_PATH=$2;;
                --image-tag) IMAGE_TAG=$2;;
                --output) OUTPUT_DIR=$2;;
            esac
            shift 2;;
        --help)
            echo "用法：bash build.sh [--base-image 基础镜像] [--image-path 镜像路径] [--image-tag 组件版本tag] [--image 完整镜像引用] [--output 导出目录]"
            exit 0;;
        *) die "未知参数：$1";;
    esac
done
[[ -n "$BASE_IMAGE" && -n "$IMAGE_PATH" && -n "$OUTPUT_DIR" ]] || die "构建参数不能为空"
[[ ! $IMAGE_PATH =~ [[:space:]@] ]] || die "镜像路径包含无效字符"
[[ $IMAGE_TAG =~ ^${component}-[0-9]+\.[0-9]+-r[0-9]+$ ]] || die "tag 必须为 ${component}-大版本号.小版本号-r修订版本号，例如 ${component}-1.24-r3"
version=${IMAGE_TAG#${component}-}
IMAGE_REF="${IMAGE_PATH}:${IMAGE_TAG}"
for tool in docker gzip mktemp; do command -v "$tool" >/dev/null || die "缺少工具：$tool"; done
[[ $(docker info --format '{{.OSType}}') == linux ]] || die "需要 Linux Docker 引擎"
case "$(docker info --format '{{.Architecture}}')" in
    x86_64|amd64) arch=amd64;;
    aarch64|arm64) arch=arm64;;
    *) die "支持 amd64 和 arm64 架构";;
esac
# 小写代理优先，显式空值保留，仅未设置时回退大写；HTTPS 未设置时沿用 HTTP。
export http_proxy="${http_proxy-${HTTP_PROXY-}}"
export https_proxy="${https_proxy-${HTTPS_PROXY-${http_proxy}}}"
export no_proxy="${no_proxy-${NO_PROXY-}}"
export HTTP_PROXY="$http_proxy" HTTPS_PROXY="$https_proxy" NO_PROXY="$no_proxy"
export DOCKER_BUILDKIT=1
echo "[1/3] 构建 ${component} ${version}，目标 linux/${arch}"
# 使用 Docker 预定义代理参数，不将代理固化为运行镜像 ENV。
docker build --progress=plain --platform "linux/${arch}" \
    --build-arg "BASE_IMAGE=$BASE_IMAGE" --build-arg "VERSION=$version" \
    --build-arg http_proxy --build-arg https_proxy --build-arg no_proxy \
    --build-arg HTTP_PROXY --build-arg HTTPS_PROXY --build-arg NO_PROXY \
    --file "$project_dir/Dockerfile" --tag "$IMAGE_REF" "$project_dir"
echo "[2/3] 导出镜像"
mkdir -p -- "$OUTPUT_DIR"
OUTPUT_DIR=$(cd -- "$OUTPUT_DIR" && pwd -P)
archive="$OUTPUT_DIR/hmengine-dns-${IMAGE_TAG}-${arch}.tar.gz"
archive_tmp=$(mktemp "$OUTPUT_DIR/.hmengine-dns-image.XXXXXXXX.tar.gz")
trap 'rm -f -- "$archive_tmp"' EXIT
docker save "$IMAGE_REF" | gzip -c > "$archive_tmp"
mv -f -- "$archive_tmp" "$archive"
trap - EXIT
echo "[3/3] 镜像制作完成：$IMAGE_REF"
echo "镜像文件：$archive"
