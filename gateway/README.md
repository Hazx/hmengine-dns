# HMengine-DNS 网关入口

网关接收客户端 DNS 查询，使用缓存响应，并将需要查询的请求转发到健康后端。

[返回项目介绍](../README.md)

以下构建与验证命令均在本目录执行。独立复制本目录即可构建，不需要后端或控制器的源码。

# 组件版本

- 本组件版本：`1.14-r0`
- 默认镜像：`hazx/hmengine-dns:gateway-1.14-r0`

- Go 语言基线：1.24
- DNS 协议库：`github.com/miekg/dns v1.1.68`
- YAML：`go.yaml.in/yaml/v3 v3.0.4`
- 编译与运行基础镜像：`ubuntu:resolute-20261123`

完整依赖见本目录 `go.mod`、`go.sum`。镜像编译使用基础发行版提供的 `golang-go`。

# 使用镜像

程序和运行镜像统一使用北京时间（UTC+8），无需挂载宿主机时区文件。

复制 `config.example.yaml` 为部署配置，填写后端地址，并将 `internal_password` 配置为与关联后端、控制器相同的随机密码。内部连接密码为 24 至 1024 字节，配置修改后重启生效。

```shell
docker run -d \
    --name dns-gateway-1 \
    -v /path/to/hmengine-dns/data-gateway:/var/lib/hmengine-dns \
    -v /path/to/hmengine-dns/config-gateway.yaml:/etc/hmengine-dns/config.yaml:ro \
    --network host \
    --restart unless-stopped \
    hazx/hmengine-dns:gateway-1.14-r0
```

路径或端口 | 用途
---|---
`/etc/hmengine-dns/config.yaml` | 网关配置
`53/TCP`、`53/UDP` | 客户端 DNS 入口
`8054/TCP` | 网关指标、状态及缓存管理 API
`/var/lib/hmengine-dns/` | 单个网关独占的可写目录，保存实例标识。容器重建时保留，不与后端或其他网关共用

### 内部通信

模板密码仅作占位，启动前必须替换。可以用 `internal_password_file` 指定只读密码文件，同时将 `internal_password` 留空。默认基础模式支持兼容版本。增强模式要求独立的组件证书和双向 TLS。各项连接、证书、认证容量和轮换设置见[组件通信与认证](COMMUNICATION.md)。

# 配置参数

参数 | 功能说明 | 参数值 | 默认值
---|---|---|---
`name` | 网关名称 | 非空字符串 | 必填
`instance_id_file` | 本机持久实例标识，首次启动创建 | 可写文件路径 | `/var/lib/hmengine-dns/gateway.id`
`snapshot_timeout` | 后台规则快照同步时限 | 1ms 至 5m | `10s`
`snapshot_concurrency` | 快照同步并发上限 | 1 至 64 | `4`
`snapshot_retry_interval` | 快照失败重试间隔 | 100ms 至 1m | `2s`
`listen` | TCP 与 UDP DNS 监听地址 | IP:端口 | `0.0.0.0:53`
`backends` | 后端名称、URL | 节点列表 | 必填
`backends[].expected_name` | 后端实际节点名，使用本地别名时填写，空时按 `name` 核对 | 节点名 | 空字符串
`heartbeat_interval` | 后端心跳检测间隔 | 时间字符串 | `10s`
`heartbeat_timeout` | 单次心跳超时 | 时间字符串 | `2s`
`query_timeout` | 请求总超时，包括其他后端重试 | 时间字符串 | `4s`
`backend_timeout` | 单个后端尝试上限，仍受本次剩余时间限制 | 至少 `1ms` | `3200ms`
`max_backend_attempts` | 单次查询最多尝试的不同健康后端数 | 1 至 64 | `2`
`max_prefetch` | 预刷新并发上限，实际不超过 `max_inflight` 的四分之一 | 1 至 65536 | `128`
`cache_memory` | 缓存内存预算 | 正整数加 `MB` 或 `GB` | `128MB`
`cache_entries` | 可选缓存总条数上限，`0` 时仅按预算控制 | 非负整数 | `0`
`max_inflight` | 同时执行的回源任务总上限，含后台预刷新 | 正整数 | `4096`
`max_waiters_per_key` | 单个查询允许附加的等待者 | 1 至 65536 | `256`
`max_waiters` | 所有查询允许附加的等待者总数 | 1 至 1048576 | `8192`
`prefetch_before` | 提前刷新窗口上限，0s 关闭 | 非负时长 | `5s`
`prefetch_ratio` | 提前刷新窗口占原始有效期的最大比例 | (0, 1] | `0.1`
`prefetch_min_hits` | 同一条目触发预刷新前的最低命中次数 | 1 至 1000000 | `3`
`prefetch_retry_min` | 刷新失败后的初始退避间隔 | 至少 1ms | `2s`
`prefetch_retry_max` | 失败退避间隔上限 | 不小于初始间隔且不超过 1h | `30s`
`block_top_domains` | 是否记录通配规则命中的热门子域名 | 布尔值 | `false`
`http.listen` | 管理监听地址 | IP:端口 | `0.0.0.0:8054`
`http.cert` / `http.key` | HTTPS 证书及私钥 | 同时配置 | 空
`http.allowed_cidrs` | 管理 API 允许的来源网段 | CIDR 列表 | 内网及回环
`internal_password` | 内部 API 双向认证密码，关联组件保持一致 | 24 至 1024 字节 | 与密码文件二选一

# 缓存与健康行为

心跳与快照同步分别调度。优先确认心跳和数据归属，再按需取得与目标版本匹配的策略及屏蔽快照。可向同组同版本节点换源。规则未就绪时仍受转发保护，普通解析失败不改变心跳判定。

同一查询的等待者共享回源任务。实际回源与合并等待分别限流。热点缓存的提前刷新窗口取固定上限和有效期比例中的较小值，再略微错开刷新时间。刷新失败逐步延长重试间隔，正常有效期不变。

故障期间先复核来源、视图、域名及别名、解析变更和业务期限。同组候选优先使用有效答案，再按已确认的解析修订和写入时间选择。已知被替代的答案不会因副本掉线再次生效。

- 网关通过签名心跳核对后端身份和健康状态，并轮询符合当前数据、策略条件的健康后端。落后副本不消耗新回源的重试名额。转发失败时，可在请求总超时范围内尝试其他健康后端。
- 网关按原始客户端 IP 隔离缓存和合并请求。屏蔽快照使用已启用视图的名称、来源网段及顺序，按优先级首次命中。视图匹配范围变化由心跳版本通知，管理备注不影响缓存。
- 访问策略由控制器集中管理。网关通过签名心跳按组按需加载来源与域名策略，按最长来源前缀判断权限，在正常缓存、故障缓存和转发响应上检查域名及别名。策略快照下载失败时保留上次成功版本，在线节点与快照不一致时暂停使用该节点的答案。心跳健康独立判定。
- `GET /api/policies/stats?cluster_id=组标识&minutes=1440` 返回策略同步状态、动作汇总与规则命中。指定 `id` 查看规则的各版本趋势，`sync=1` 仅查询同步状态。统计驻留内存，最多保留最近 24 小时，明细受容量限制，`limited` 标记不完整的明细。

- 域名屏蔽快照随心跳版本按需同步。网关在响应前检查查询名称和 CNAME 目标，屏蔽命中时返回 `NXDOMAIN`。后端失联期间继续使用最后同步的规则，并按本机时间判断到期。仅调整屏蔽规则时保留无关的解析缓存。
- 经认证的 `GET /api/blocks/stats?cluster_id=组标识` 返回快照同步情况及各规则最近 24 小时的命中汇总。添加 `id` 参数可查询单条规则的分时统计。每次客户端响应只归因一次，统计按分钟滚动，重启后重新积累。最近命中时间在进程内有界保留。
- `block_top_domains` 开启时，网关在内存中按小时维护近似热门子域名，每条规则至多 20 个，全局至多 4096 个，不记录客户端地址。
- 全部后端失联时，允许使用超过 DNS TTL 的缓存，响应 TTL 为 30 秒，仍受业务到期时间限制。明确到期的临时记录及依赖它的别名不再返回。缓存未命中时返回 `SERVFAIL`。后端恢复后按正常 TTL 处理。
- 心跳提供连续的缓存变更范围时，网关按查询名、别名、区域、视图和实际使用的上游组更新。无法核对连续性时清空对应后端的旧缓存。通过管理接口选择性清理仍然可用。
- 网关在返回本地 A、AAAA 地址时应用记录集设置，缓存命中也按请求排序。正常查询不另行检测业务服务。EDNS 响应按客户端请求重建，UDP 默认 512 字节，最大 1232 字节，截断后客户端可使用 TCP 查询。
- 缓存超过预算或条数限制时，优先淘汰最久未使用的记录。设置容器内存上限时，除缓存预算外还需为 Go 运行时和并发请求预留空间。

# 管理接口

方法 | 路径 | 用途
---|---|---
GET | `/api/about` | 当前网关的公开构建信息，须内部认证
GET | `/api/notices` | 当前网关的许可原文及第三方模块索引，须内部认证
GET | `/api/status` | 网关及后端心跳状态
GET | `/api/policies/stats` | 分组策略同步状态、命中趋势和各版本规则统计
GET | `/api/metrics` | 请求、错误、转发、缓存及延迟指标
GET | `/api/cache?name=app.example.` | 兼容查询，最多 1000 项
POST | `/api/diagnostics` | 只读检查查询条件、规则和缓存，见[诊断接口](API.md)
POST | `/api/cache/query` | 按条件浏览缓存及有效、过期数量
POST | `/api/cache/preview`、`/api/cache/execute`、`/api/cache/receipt` | 清理预览、提交和操作回执
POST | `/api/cache/clear` | 兼容条件清理，须明确提供后端、精确域名、区域或类型，空条件无效

`/api/status` 分开报告心跳 `healthy` 和转发就绪 `ready`。访问策略待同步或后端落后于有效屏蔽快照时，心跳仍可正常，转发受限。`outage` 仅在全部心跳均不健康时为真。`/api/metrics` 的 `resources` 为进程资源采样，`slots_used` 和 `slots_limit` 为转发与预刷新共用的并发占用及上限。

「网关诊断」按查询来源、报文参数和各后端的缓存键检查当前快照。检查不会转发 DNS 请求、更新 LRU、触发预刷新或改变轮询和命中计数。后端全部失联时继续按故障缓存规则推演。

分页查询发送 `{"page":1,"size":25,"filter":{"zone":"example.com"}}`。每页最多 200 条。默认视图使用 `@default`，客户端可填写单个 IP 或对齐的 CIDR。筛选、排序、关联别名、完整应答及缓存指标见[管理接口说明](API.md#网关缓存管理)。

清理时使用 `id`、`actor` 和 `filter` 预览。搜索词不用于清理，单条清理用条目标识 `filter.id`，全量清理必须单独指定 `filter.all=true`。提交时带上原参数和预览返回的 `token`。预览有效期 2 分钟，切换故障模式后须重新预览。已替换的条目及预览后新增的缓存保留。使用同一操作 ID 和操作者查询回执，回执在网关内存中最多保留 30 分钟，重启后清空。

状态和指标接口均返回 `cache_entries`（条目数）、`cache_budget_bytes`（预算）、`cache_used_bytes`（计费用量）及 `cache_evictions`（累计容量淘汰次数）。手动清理和后端版本变化不计入容量淘汰次数。

`/api/metrics` 的 `latency_paths` 分别提供缓存命中（`cache`）与转发（`forward`）的累计延迟桶 `counts`，共用 `latency_bounds_us`。直接使用过期缓存也计入缓存命中。转发延迟包括等待和重试，后台预刷新不会单独计入客户端请求。2000 至 3000ms 的延迟桶按 100ms 分段。

转发路径的 `failed_counts` 单独统计最终失败请求的耗时。`servfail_counts` 按后端名称记录这些失败请求中明确返回 SERVFAIL 的后端，耗时使用网关端到端口径。同一次转发可能经过多个后端，不能将各后端计数相加作为客户端失败数。

指标接口 `/api/metrics` 提供进程启动时间 `started_at` 和运行秒数 `uptime_seconds`。`duration_us` 为请求累计耗时（微秒），`blocked` 和 `refused` 分别统计域名屏蔽和拒绝查询的响应次数。`latency_bounds_us` 是延迟桶上界（微秒），`latency_counts` 为各桶的累计次数，最后一个桶记录超过 10 秒的请求。

`cache_window` 统计最近 24 小时的客户端请求总量、缓存命中、过期缓存响应和屏蔽请求。网关在固定容量内存环中每 10 秒保存一次计数快照，按经过时长滚动，跨零点不清零，不依赖控制器在线；统计读取不向 DNS 请求路径增加锁。窗口边界以 10 秒采样精度处理，调度延迟时报告实际覆盖时长。网关重启后重新积累，完整指标历史的保留期限不影响此窗口。

字段 | 含义
---|---
`schema` | 窗口格式版本，固定为 `1`
`available` | 是否存在可用的窗口基线；长时间采样中断且无有效基线时为 false
`window_seconds` / `resolution_seconds` | 固定窗口 `86400` 秒、采样粒度 `10` 秒
`requests` / `cache_hits` / `stale` / `blocked` | 窗口内次数，使用十进制字符串保持整数精度
`covered_seconds` | 实际覆盖秒数，不超过 86400
`complete` | 是否已覆盖完整窗口，允许采样粒度内的边界差异
`from` / `as_of` | 实际覆盖起止时间，RFC3339 格式

接口使用基于 `internal_password` 的请求与响应签名，签名覆盖请求来源信息、正文和响应数据版本，并拒绝过期或重复请求。控制器自动处理内部认证；Web 用户角色由控制器服务端检查。节点时钟需保持同步，允许的请求时间偏差为 30 秒。内部密码不随 HTTP 请求传输；HTTPS 由 `http.cert`、`http.key` 配置。

# 编译与打包

```shell
bash build.sh
bash build.sh --base-image ubuntu:resolute-20261123 --image your-registry/hmengine-dns:gateway-1.14-r0
```

`BASE_IMAGE`、`IMAGE_PATH`、`IMAGE_TAG`、`IMAGE_REF`、`OUTPUT_DIR`、`SOURCE_URL` 也可通过环境变量设置，命令行参数优先。归档默认导出至本组件 `build.sh` 同级的 `output/`。构建上下文仅为本目录，其中排除 `output/`。构建支持 amd64、arm64，继承打包节点的大小写 HTTP 代理变量。基础镜像拉取由 Docker 引擎网络配置负责。


## 镜像路径、tag 与程序版本

`build.sh` 前部可直接配置：

```shell
IMAGE_PATH=${IMAGE_PATH:-hazx/hmengine-dns}
IMAGE_TAG=${IMAGE_TAG:-gateway-1.14-r0}
```

支持 `--image-path`、`--image-tag`，以及对应环境变量；也可使用 `--image` 或 `IMAGE_REF` 指定包含 tag 的完整镜像引用。命令行按出现顺序覆盖环境中的对应配置。

tag 必须符合 `gateway-大版本号.小版本号-r修订版本号`。程序版本从 tag 提取并在 Docker 编译阶段注入，镜像版本标签及导出文件使用同一版本；默认归档名为 `hmengine-dns-gateway-1.14-r0-<架构>.tar.gz`。

默认版本保持 `1.14-r0`，不会因构建、提交或功能修改自动递增。程序启动日志输出版本，也可用 `hmengine-dns-gateway -version` 单独查询；直接从源码试编译时，可通过 `-ldflags="-X main.Version=1.14-r0"` 显式指定版本。

## 源码归档与构建清单

在 Linux 上使用 Bash、Docker BuildKit、GNU tar、gzip 和 GNU coreutils。`build.sh` 将 `.dockerignore` 中逐项列出的文件打包，以同一份快照构建镜像。新增源码或随附文件时，请同步维护清单。不要将真实配置、密钥或备份写入交付文件。

每次构建在输出目录生成以下配套文件。

- `hmengine-dns-gateway-1.14-r0-<架构>.tar.gz` 为 Docker 镜像，可交给 `docker load`。
- `hmengine-dns-gateway-1.14-r0-source-<SHA256>.tar.gz` 为组件源码，解压后可在该目录运行 `bash build.sh`。
- `hmengine-dns-gateway-1.14-r0-<架构>-build.json` 记录镜像 ID、源码信息、构建时间和两份归档的 SHA-256。重新构建相同 tag 会更新镜像归档和清单，可按 `source_digest` 区分源码。

`SOURCE_URL` 默认留空，也可在构建时指定用户可访问的 HTTP(S) 源码地址，命令行参数优先。该地址会公开显示，请使用固定版本的地址，不含账号、密码、查询参数或片段。

```shell
bash build.sh --source-url https://example.org/releases/gateway-1.14-r0/source/
```

在官方仓库中构建时，脚本核对工作区、远端跟踪引用和快照内容。能确认提交且未指定地址时使用该提交的 GitHub 目录。独立目录或存在本地修改时仍可构建，无法确认的提交号留空。脚本不会上传文件。分发前请核对实际源码获取渠道及第三方材料，`source_digest` 仅校验本次生成的源码包。

## 构建依赖镜像

编译和运行镜像安装系统包时，`amd64` 使用清华 Ubuntu 镜像，`arm64` 使用清华 Ubuntu Ports 镜像。APT 根据基础镜像的 Ubuntu 发行代号配置常规、更新、安全和 backports 仓库，继续验证 Ubuntu 官方签名。[Ubuntu 镜像](https://mirrors.tuna.tsinghua.edu.cn/help/ubuntu/) · [Ubuntu Ports 镜像](https://mirrors.tuna.tsinghua.edu.cn/help/ubuntu-ports/)

Go 模块默认通过阿里云镜像 `https://mirrors.aliyun.com/goproxy/` 下载。可在 `build.sh` 前部修改 `GOPROXY`，填写一个支持 `/sumdb/sum.golang.org` 的镜像地址。构建阶段从同一镜像获取校验数据，保留项目的 `go.sum` 和 Go 官方签名校验。镜像不可用或缺包时构建会报错。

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

# 离线查询

```shell
docker run --rm hazx/hmengine-dns:gateway-1.14-r0 -about
```

用 `-version` 仅查看版本，`-build-info` 输出构建信息 JSON，`-license` 输出许可正文，`-notices` 输出第三方声明和许可材料，`-source` 查看源码获取方式。以上命令均支持双连字符，无需配置文件，不启动服务。

镜像内的 `/usr/share/doc/hmengine-dns/` 包含 [版权信息](COPYRIGHT)、[授权说明](LICENSING.md)、`LICENSE`、第三方声明、`licenses/` 和 `BUILD-INFO.json`，无需挂载。

`io.hmengine.dns.project-license` 标明项目原创部分的许可。`org.opencontainers.image.licenses` 汇总应用及所用 Go 模块的主要许可。文件级附加条款、例外和基础系统包的许可见各自声明。

# 验证方法

```shell
go test ./...
go vet ./...
go test -race ./...
go build -o /tmp/hmengine-dns-gateway .
```

将试编译二进制保存在源码目录之外。多个网关分别维护配置、缓存和心跳，不依赖彼此或控制器在线。

# 开源协议 / License

Copyright © 2026-2027 Hazx

本组件的原创部分采用 [AGPL-3.0-only](LICENSE)。第三方材料保留各自许可。

Original portions of this component are licensed under [AGPL-3.0-only](LICENSE). Third-party materials retain their own licenses.

[第三方声明 / Third-party notices](THIRD-PARTY-NOTICES.md) · [商业授权咨询 / Commercial licensing](mailto:hazx632823367@gmail.com)
