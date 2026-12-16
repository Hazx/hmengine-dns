# HMengine-DNS 网关入口

本目录提供独立的 DNS 网关 Go 项目，监听 TCP/UDP 53，负责后端轮询、解析缓存、心跳检测和缓存管理。

[返回项目介绍](../README.md)

以下构建与验证命令均在本目录执行。独立复制本目录即可构建，不需要后端或控制器的源码。

# 组件版本

- 本组件版本：`1.0-r0`
- 默认镜像：`hazx/hmengine-dns:gateway-1.0-r0`

- Go 语言基线：1.24
- DNS 协议库：`github.com/miekg/dns v1.1.68`
- YAML：`go.yaml.in/yaml/v3 v3.0.4`
- 编译与运行基础镜像：`ubuntu:resolute-20261123`

完整依赖见本目录 `go.mod`、`go.sum`。镜像编译使用基础发行版提供的 `golang-go`。

# 使用镜像

复制 `config.example.yaml` 为部署配置，填写后端地址，并将 `internal_password` 配置为与关联后端、控制器相同的随机密码。内部连接密码为 24 至 1024 字节，配置修改后重启生效。

```shell
docker run -d \
    --name gateway-1 \
    --network hmengine-dns \
    --restart unless-stopped \
    -p 53:53/tcp -p 53:53/udp \
    -v /path/to/gateway/config.yaml:/etc/hmengine-dns/config.yaml:ro \
    hazx/hmengine-dns:gateway-1.0-r0
```

路径或端口 | 用途
---|---
`/etc/hmengine-dns/config.yaml` | 网关配置
`53/TCP`、`53/UDP` | 客户端 DNS 入口
`8054/TCP` | 网关指标、状态及缓存管理 API

# 配置参数

参数 | 功能说明 | 参数值 | 默认值
---|---|---|---
`name` | 网关名称 | 非空字符串 | 必填
`listen` | TCP 与 UDP DNS 监听地址 | IP:端口 | `0.0.0.0:53`
`backends` | 后端名称、URL | 节点列表 | 必填
`heartbeat_interval` | 后端心跳检测间隔 | 时间字符串 | `10s`
`heartbeat_timeout` | 单次心跳超时 | 时间字符串 | `2s`
`query_timeout` | 请求总超时，包括其他后端重试 | 时间字符串 | `3s`
`cache_memory` | 缓存预算，包括报文、键、元数据及估算管理开销 | 正整数加 `MB` 或 `GB` | `128MB`
`cache_entries` | 可选缓存总条数上限，`0` 时仅按预算控制 | 非负整数 | `0`
`max_inflight` | 缓存未命中与预刷新并发上限 | 正整数 | `4096`
`prefetch_before` | 缓存剩余 TTL 达阈值时后台刷新，0 禁用 | 时间字符串 | `5s`
`allowed_cidrs` | 允许 DNS 查询的来源网段 | CIDR 列表 | 内网及回环
`http.listen` | 管理监听地址 | IP:端口 | `0.0.0.0:8054`
`http.cert` / `http.key` | HTTPS 证书及私钥 | 同时配置 | 空
`http.allowed_cidrs` | 管理 API 允许的来源网段 | CIDR 列表 | 内网及回环
`internal_password` | 内部 API 双向认证密码，关联组件保持一致 | 24 至 1024 字节 | 必填

# 缓存与健康行为

- 启动后立即检测每个后端，此后按配置间隔检测。每次有效心跳决定该后端健康与否，DNS 成败不改变健康状态。
- 对健康后端轮询；传输失败或服务失败时，在总超时范围内尝试其他健康后端。
- 缓存按客户端来源、DNS 请求选项及后端分别隔离，避免不同视图或独立后端的数据混用。
- 后端心跳的归属或解析版本变化时，使对应后端缓存失效；备注变更不改变解析版本。
- TTL 到期后保留记录供故障时使用。新增记录超出预算或条数上限时，优先淘汰最久未使用的记录。成功命中会更新使用顺序，包括故障期间命中过期记录。单条记录超过预算时跳过缓存，解析结果照常返回。进程重启后清空缓存。
- 容量按 1024 进位，`1MB` 为 1,048,576 字节，`1GB` 为 1024MB。缓存预算按缓存的报文缓冲、键和元数据加上每条 256 字节的估算管理开销计算。配置容器内存时，还要为 Go 运行时及并发请求预留空间。
- 全部后端心跳不健康时，命中记录可继续响应；过期记录的响应 TTL 为 30 秒，未命中返回 SERVFAIL。
- 至少一个后端心跳恢复后退出过期缓存模式。预刷新失败不延长原缓存的有效 TTL。
- 状态与指标提供 JSON 接口；缓存列表返回最多 1000 条，支持按域名查询；缓存清理支持域名、区域和记录类型。

# 管理接口

方法 | 路径 | 用途
---|---|---
GET | `/api/status` | 网关及后端心跳状态
GET | `/api/metrics` | 请求、错误、转发、缓存及延迟指标
GET | `/api/cache?name=app.example.` | 缓存列表
POST | `/api/cache/clear` | 清理缓存，JSON 字段为 `backend`、`name`、`zone`、`type`，空条件表示全部

状态和指标接口均返回 `cache_entries`（条目数）、`cache_budget_bytes`（预算）、`cache_used_bytes`（计费用量）及 `cache_evictions`（累计容量淘汰次数）。手动清理和后端版本变化不计入容量淘汰次数。

接口使用基于 `internal_password` 的请求与响应签名，签名覆盖请求来源信息、正文和响应数据版本，并拒绝过期或重复请求。控制器自动处理内部认证；Web 用户角色由控制器服务端检查。节点时钟需保持同步，允许的请求时间偏差为 30 秒。内部密码不随 HTTP 请求传输；HTTPS 由 `http.cert`、`http.key` 配置。

# 编译与打包

```shell
bash build.sh
bash build.sh --base-image ubuntu:resolute-20261123 --image your-registry/hmengine-dns:gateway-1.0-r0
```

`BASE_IMAGE`、`IMAGE_PATH`、`IMAGE_TAG`、`IMAGE_REF`、`OUTPUT_DIR` 也可通过环境变量设置；命令行参数优先。导出目录默认为 `${project_dir}/../../output`，在本项目中与“代码”目录同级，目录名为英文 `output/`。构建上下文仅为本目录，支持 amd64、arm64，继承打包节点的大小写 HTTP 代理变量；基础镜像拉取由 Docker 引擎网络配置负责。


## 镜像路径、tag 与程序版本

`build.sh` 前部可直接配置：

```shell
IMAGE_PATH=${IMAGE_PATH:-hazx/hmengine-dns}
IMAGE_TAG=${IMAGE_TAG:-gateway-1.0-r0}
```

支持 `--image-path`、`--image-tag`，以及对应环境变量；也可使用 `--image` 或 `IMAGE_REF` 指定包含 tag 的完整镜像引用。命令行按出现顺序覆盖环境中的对应配置。

tag 必须符合 `gateway-大版本号.小版本号-r修订版本号`。程序版本从 tag 提取并在 Docker 编译阶段注入，镜像版本标签及导出文件使用同一版本；默认归档名为 `hmengine-dns-gateway-1.0-r0-<架构>.tar.gz`。

默认版本保持 `1.0-r0`，不会因构建、提交或功能修改自动递增。程序启动日志输出版本，也可用 `hmengine-dns-gateway -version` 单独查询；直接从源码试编译时，可通过 `-ldflags="-X main.Version=1.0-r0"` 显式指定版本。

## 构建依赖镜像

编译和运行镜像安装系统包时，`amd64` 使用清华 Ubuntu 镜像，`arm64` 使用清华 Ubuntu Ports 镜像。APT 根据基础镜像的 Ubuntu 发行代号配置常规、更新、安全和 backports 仓库，继续验证 Ubuntu 官方签名。[Ubuntu 镜像](https://mirrors.tuna.tsinghua.edu.cn/help/ubuntu/) · [Ubuntu Ports 镜像](https://mirrors.tuna.tsinghua.edu.cn/help/ubuntu-ports/)

Go 模块通过 `https://goproxy.cn` 下载。校验数据经同一站点获取，继续使用官方校验签名和项目的 `go.sum`。镜像不可用或缺包时构建会报错。[Goproxy.cn](https://goproxy.cn/status/)

基础镜像由 Docker 引擎拉取。使用境内镜像仓库时，可通过 `BASE_IMAGE` 或 `--base-image` 指定对应的 Ubuntu 镜像。

## 构建代理

`build.sh` 自动读取当前进程已导出的 `http_proxy`、`https_proxy`、`no_proxy`，兼容 `HTTP_PROXY`、`HTTPS_PROXY`、`NO_PROXY`，无需手工补充 Docker 构建参数。

- 小写变量优先，仅未设置时回退对应大写变量；显式空值保留。
- HTTPS 代理未设置时沿用 HTTP 代理，`no_proxy` 原样传递。
- 归一化后的大小写变量通过 Docker 预定义代理构建参数传入，供 APT、Go 模块下载等构建步骤使用；脚本不输出代理值，不将代理固化为运行镜像环境。
- 变量中的代理地址须能从构建容器访问。拉取基础镜像使用 Docker daemon/BuildKit 自身的网络与代理配置。

例如在执行构建入口的同一环境中设置：

```shell
export http_proxy=http://proxy.example.com:3128
export https_proxy=http://proxy.example.com:3128
export no_proxy=localhost,127.0.0.1,.internal.example
bash build.sh
```

# 验证方法

```shell
go test ./...
go vet ./...
go test -race ./...
go build -o /tmp/hmengine-dns-gateway .
```

将试编译二进制保存在源码目录之外。多个网关分别维护配置、缓存和心跳，不依赖彼此或控制器在线。
