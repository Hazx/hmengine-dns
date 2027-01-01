#!/bin/bash
# Copyright (c) 2026-2027 Hazx
# SPDX-License-Identifier: AGPL-3.0-only

set -euo pipefail

# 镜像路径、tag 和公开源码地址。版本仅在用户明确要求时更新。
component=controller
IMAGE_PATH=${IMAGE_PATH:-hazx/hmengine-dns}
IMAGE_TAG=${IMAGE_TAG:-controller-1.57-r0}
BASE_IMAGE=${BASE_IMAGE:-ubuntu:resolute-20261123}
# 构建使用独立的 Go 模块镜像，同时从该站获取官方签名的校验数据。
GOPROXY=https://mirrors.aliyun.com/goproxy/
SOURCE_URL=${SOURCE_URL:-}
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
        --base-image|--image|--image-path|--image-tag|--output|--source-url)
            (($# >= 2)) || die "参数 $1 缺少值"
            case "$1" in
                --base-image) BASE_IMAGE=$2;;
                --image) split_image "$2";;
                --image-path) IMAGE_PATH=$2;;
                --image-tag) IMAGE_TAG=$2;;
                --output) OUTPUT_DIR=$2;;
                --source-url) SOURCE_URL=$2;;
            esac
            shift 2;;
        --help)
            echo "用法：bash build.sh [--base-image 基础镜像] [--image-path 镜像路径] [--image-tag 组件版本tag] [--image 完整镜像引用] [--output 导出目录] [--source-url 公开源码地址]"
            exit 0;;
        *) die "未知参数：$1";;
    esac
done
[[ -n "$BASE_IMAGE" && -n "$IMAGE_PATH" && -n "$OUTPUT_DIR" ]] || die "构建参数不能为空"
image_pattern='^[][a-zA-Z0-9._:/-]+$'
[[ $IMAGE_PATH =~ $image_pattern && $IMAGE_PATH != -* ]] || die "镜像路径包含无效字符"
[[ $IMAGE_TAG =~ ^${component}-[0-9]+\.[0-9]+-r[0-9]+$ ]] || die "tag 必须为 ${component}-大版本号.小版本号-r修订版本号，例如 ${component}-1.57-r0"
if [[ -n $SOURCE_URL ]]; then
    url_pattern='^https?://([a-zA-Z0-9][a-zA-Z0-9.-]*|\[[a-fA-F0-9:]+\])(:([0-9]{1,5}))?(/[a-zA-Z0-9._~/-]*)?$'
    [[ $SOURCE_URL =~ $url_pattern ]] || die "源码地址仅允许公开 HTTP(S) 地址，不可含凭据、查询参数或片段"
    port=${BASH_REMATCH[3]}
    [[ -z $port ]] || ((10#$port > 0 && 10#$port <= 65535)) || die "源码地址端口无效"
fi
version=${IMAGE_TAG#${component}-}
IMAGE_REF="${IMAGE_PATH}:${IMAGE_TAG}"
for tool in docker tar gzip mktemp sha256sum date; do command -v "$tool" >/dev/null || die "缺少工具：$tool"; done
[[ $(docker info --format '{{.OSType}}') == linux ]] || die "需要 Linux Docker 引擎"
case "$(docker info --format '{{.Architecture}}')" in
    x86_64|amd64) arch=amd64;;
    aarch64|arm64) arch=arm64;;
    *) die "支持 amd64 和 arm64 架构";;
esac

# .dockerignore 的 !行逐个列明文件，不允许通配、路径跳转或链接。
read_manifest() {
    local entry file path
    local pattern='^(\.dockerignore|\.gitignore|Dockerfile|build\.sh|apt-mirror\.sh|go\.mod|go\.sum|config\.example\.yaml|LICENSE|COPYRIGHT|[A-Z-]+\.md|(internal/[a-z0-9_]+/)?[a-zA-Z0-9_]+\.go|web/[a-zA-Z0-9_-]+\.(js|css|html)|web/dropdown\.svg|web/help-[a-zA-Z0-9_-]+\.json|licenses/([a-zA-Z0-9_-]+/)?[a-zA-Z0-9_.-]+\.txt)$'
    [[ -f .dockerignore && ! -L .dockerignore ]] || die ".dockerignore 清单无效"
    while IFS= read -r entry || [[ -n $entry ]]; do
        case $entry in
            ''|'#'*|'**') continue;;
            '!'*) file=${entry#!};;
            *) die ".dockerignore 只允许 ** 与逐文件白名单：$entry";;
        esac
        [[ $file =~ $pattern ]] || die ".dockerignore 含非源码路径：$file"
        path=$file
        while [[ $path == */* ]]; do
            path=${path%/*}
            [[ ! -L $path ]] || die "源码目录不可为符号链接：$path"
        done
        [[ -f $file && ! -L $file ]] || die "缺失或非普通文件：$file"
        files+=("$file")
    done < .dockerignore
    # 新程序文件应明确纳入清单，避免构建时静默遗漏。
    local listed=" ${files[*]} "
    shopt -s nullglob
    for file in .dockerignore .gitignore Dockerfile build.sh apt-mirror.sh go.mod go.sum config.example.yaml \
        LICENSE COPYRIGHT LICENSING.md THIRD-PARTY-NOTICES.md README.md *.go internal/*/*.go \
        web/*.js web/*.css web/*.html web/dropdown.svg web/help-*.json licenses/*.txt licenses/*/*.txt; do
        [[ $listed == *" $file "* ]] || die "请核对 .dockerignore 源码清单：$file"
    done
    shopt -u nullglob
}

# 仅在原仓库、工作区干净、提交已由远端跟踪且每个文件与提交一致时标记版本。
source_revision() {
    local origin head remote dirty actual committed
    local -a g=(git --no-optional-locks -C "$project_dir")
    command -v git >/dev/null || return 1
    [[ $("${g[@]}" rev-parse --show-prefix) == "$component/" ]] || return 1
    origin=$("${g[@]}" remote get-url origin) || return 1
    case ${origin%.git} in
        https://github.com/Hazx/hmengine-dns|git@github.com:Hazx/hmengine-dns|ssh://git@github.com/Hazx/hmengine-dns) ;;
        *) return 1;;
    esac
    head=$("${g[@]}" rev-parse --verify HEAD) || return 1
    [[ $head =~ ^[a-f0-9]{40}$ ]] || return 1
    remote=$("${g[@]}" for-each-ref --count=1 --contains="$head" --format='%(refname)' refs/remotes/origin/) || return 1
    dirty=$("${g[@]}" status --porcelain --untracked-files=normal) || return 1
    [[ -n $remote && -z $dirty ]] || return 1
    committed=$(printf "$head:$component/%s\n" "${files[@]}" | "${g[@]}" cat-file --batch-check='%(objectname)') || return 1
    actual=$(cd "$work/src" && git hash-object --no-filters -- "${files[@]}") || return 1
    [[ $actual == "$committed" ]] || return 1
    printf '%s' "$head"
}

mkdir -p -- "$OUTPUT_DIR"
OUTPUT_DIR=$(cd -- "$OUTPUT_DIR" && pwd -P)
cd "$project_dir"
files=()
read_manifest
work=$(mktemp -d "$OUTPUT_DIR/.hmengine-dns.XXXXXXXX")
trap '[[ $work == "$OUTPUT_DIR"/.hmengine-dns.???????? ]] && rm -rf -- "$work"' EXIT
unset TAR_OPTIONS GZIP
echo "[1/3] 生成 ${component} ${version} 源码归档"
# 固定文件顺序、权限、时间及所有者。构建与交付共用同一份输入。
tar --format=ustar --mtime=@0 --owner=0 --group=0 --numeric-owner --mode=0644 \
    --no-recursion --hard-dereference -cf "$work/source.tar" -- "${files[@]}"
tar -tvf "$work/source.tar" | while IFS= read -r record; do
    [[ $record == -* ]] || die "源码包只接受常规文件"
done
mkdir "$work/src"
tar -xf "$work/source.tar" -C "$work/src"
gzip -n "$work/source.tar"
source_digest=$(sha256sum < "$work/source.tar.gz")
source_digest=${source_digest%% *}
source_archive="hmengine-dns-${IMAGE_TAG}-source-${source_digest}.tar.gz"
revision=$(source_revision 2>/dev/null || :)
if [[ -z $SOURCE_URL && -n $revision ]]; then
    SOURCE_URL="https://github.com/Hazx/hmengine-dns/tree/$revision/$component"
fi
build_time=$(TZ=CST-8 date '+%Y-%m-%dT%H:%M:%S+08:00')

# 小写代理优先，显式空值保留，仅未设置时回退大写；HTTPS 未设置时沿用 HTTP。
export http_proxy="${http_proxy-${HTTP_PROXY-}}"
export https_proxy="${https_proxy-${HTTPS_PROXY-${http_proxy}}}"
export no_proxy="${no_proxy-${NO_PROXY-}}"
export HTTP_PROXY="$http_proxy" HTTPS_PROXY="$https_proxy" NO_PROXY="$no_proxy"
export DOCKER_BUILDKIT=1
echo "[2/3] 构建 ${component} ${version}，目标 linux/${arch}"
# 使用 Docker 预定义代理参数，不将代理固化为运行镜像 ENV。
docker build --progress=plain --platform "linux/${arch}" \
    --build-arg "BASE_IMAGE=$BASE_IMAGE" --build-arg "VERSION=$version" \
    --build-arg "GOPROXY=${GOPROXY%/}" \
    --build-arg "SOURCE_DIGEST=$source_digest" --build-arg "SOURCE_ARCHIVE=$source_archive" \
    --build-arg "SOURCE_URL=$SOURCE_URL" --build-arg "REVISION=$revision" --build-arg "BUILD_TIME=$build_time" \
    --build-arg http_proxy --build-arg https_proxy --build-arg no_proxy \
    --build-arg HTTP_PROXY --build-arg HTTPS_PROXY --build-arg NO_PROXY \
    --file "$work/src/Dockerfile" --tag "$IMAGE_REF" "$work/src"

echo "[3/3] 导出镜像并校验镜像 ID"
archive="hmengine-dns-${IMAGE_TAG}-${arch}.tar.gz"
report="hmengine-dns-${IMAGE_TAG}-${arch}-build.json"
# 不假设镜像 ID 就是 Config 摘要。校验实际镜像标签并检查导出期间是否发生了替换。
inspect='{{.Id}} {{.Os}}/{{.Architecture}} {{index .Config.Labels "org.opencontainers.image.version"}} {{index .Config.Labels "org.opencontainers.image.created"}} {{index .Config.Labels "io.hmengine.dns.source-digest"}}'
identity=$(docker image inspect --format "$inspect" "$IMAGE_REF")
image_id=${identity%% *}
[[ $image_id =~ ^sha256:[0-9a-f]{64}$ && "$identity" == "$image_id linux/$arch $version $build_time $source_digest" ]] \
    || die "镜像信息与构建参数不一致"
docker save "$IMAGE_REF" | gzip -n > "$work/image.tar.gz"
exported=$(docker image inspect --format "$inspect" "$IMAGE_REF")
[[ $identity == "$exported" ]] || die "导出期间镜像已被替换"
image_sha=$(sha256sum < "$work/image.tar.gz")
cat > "$work/build.json" <<EOF
{
  "project": "HMengine-DNS",
  "component": "$component",
  "version": "$version",
  "build_time": "$build_time",
  "os": "linux",
  "arch": "$arch",
  "revision": "$revision",
  "source_url": "$SOURCE_URL",
  "source_archive": "$source_archive",
  "source_digest": "$source_digest",
  "image": "$IMAGE_REF",
  "image_id": "$image_id",
  "image_archive": "$archive",
  "image_sha256": "${image_sha%% *}"
}
EOF
mv -fT -- "$work/source.tar.gz" "$OUTPUT_DIR/$source_archive"
mv -fT -- "$work/image.tar.gz" "$OUTPUT_DIR/$archive"
mv -fT -- "$work/build.json" "$OUTPUT_DIR/$report"
echo "镜像文件：$OUTPUT_DIR/$archive"
echo "源码文件：$OUTPUT_DIR/$source_archive"
echo "构建清单：$OUTPUT_DIR/$report"
