# HMengine-DNS 后端服务

本目录提供独立的 DNS 后端 Go 项目，负责内网记录响应、互联网域名上游查询、公共配置持久化和高可用集群。

[返回项目介绍](../README.md)

以下构建与验证命令均在本目录执行。单独复制本目录即可使用其源码、依赖清单和构建入口。

# 组件版本

- 本组件版本：`1.0-r0`
- 默认镜像：`hazx/hmengine-dns:backend-1.0-r0`

- Go 语言基线：1.24；镜像编译阶段使用基础发行版提供的 `golang-go`
- DNS 协议库：`github.com/miekg/dns v1.1.68`
- Raft：`github.com/hashicorp/raft v1.7.3`
- SQLite 驱动：`modernc.org/sqlite v1.38.2`，不依赖 CGO
- YAML：`go.yaml.in/yaml/v3 v3.0.4`
- 编译与运行基础镜像：`ubuntu:resolute-20261123`

完整依赖版本和校验值见本目录 `go.mod`、`go.sum`。

# 使用镜像

复制 `config.example.yaml` 为部署配置，修改节点名称、数据目录、访问网段及 `internal_password`。关联网关、后端及控制器使用相同的内部连接密码，长度为 24 至 1024 字节；示例值应替换为随机密码。

## 内部路径与端口

路径或端口 | 用途
---|---
`/etc/hmengine-dns/config.yaml` | 节点专属配置，只读挂载
`/var/lib/hmengine-dns/` | 持久化数据目录，每个节点使用独立目录
`business.db` | 公共配置、域名、备注和待转存审计事件
`audit.db` | 审计历史
`raft.db`、Raft 快照目录 | 集群日志、稳定状态与快照
`5353/TCP`、`5353/UDP` | 后端直接 DNS 入口
`8053/TCP` | 管理 API、DNS wire 请求、心跳和指标
`8750/TCP` | Raft 节点间通信

## 创建容器示例

```shell
docker run -d \
    --name dns-backend-1 \
    -v /path/to/hmengine-dns/config-backend.yaml:/etc/hmengine-dns/config.yaml:ro \
    -v /path/to/hmengine-dns/data-backend:/var/lib/hmengine-dns \
    --network host \
    --restart unless-stopped \
    hazx/hmengine-dns:backend-1.0-r0
```

`hmengine-dns` 为部署者创建的 Docker 网络。跨主机部署时，使用可互访的节点地址并配置实际网络路径，不依赖容器名称自动跨主机解析。

# 配置参数

参数 | 功能说明 | 参数值 | 默认值
---|---|---|---
`name` | 唯一节点名，同时用于 Raft ID 和控制器纳管匹配 | 非空字符串 | 必填
`cluster_id` | 数据归属标识，同集群一致，独立服务分别设置 | 非空字符串 | 必填
`data_dir` | 本节点数据目录 | 可写目录 | 必填
`dns_listen` | DNS 监听地址 | IP:端口 | `0.0.0.0:5353`
`query_timeout` | 单次解析总超时 | Go 时间字符串 | `3s`
`max_upstream_queries` | 同时执行的上游查询上限，本地内存解析不占用此额度 | 正整数 | `4096`
`audit_retention` | 审计历史保留时间 | Go 时间字符串 | `720h`
`audit_max_events` | 审计历史数量清理目标，定期分批清理 | 正整数 | `100000`
`audit_max_pending` | 接收新管理写入的待转存事件阈值，达到时拒绝新变更 | 正整数 | `10000`
`http.listen` | API 监听地址 | IP:端口 | `0.0.0.0:8053`
`http.cert` / `http.key` | HTTPS 证书与私钥 | 文件路径，同时设置 | 空
`http.allowed_cidrs` | API 来源网段 | CIDR 列表 | 内网及回环
`internal_password` | 内部 API 与 Raft 双向认证密码 | 24 至 1024 字节 | 必填
`cluster.enabled` | 启用 Raft | 布尔值 | `false`
`cluster.bootstrap` | 对没有集群历史的节点初始化固定成员配置 | 布尔值 | `false`
`cluster.listen` | Raft 监听地址 | IP:端口 | `0.0.0.0:8750`
`cluster.advertise` | 其他节点连接本节点的地址 | IP:端口 | 空时使用监听地址
`cluster.peers` | 节点 ID、Raft 地址、管理 API 地址列表 | 见下方示例 | 空

`config.yaml` 在进程启动时读取。公共解析配置通过管理 API 持久化到业务库，不将节点名称或监听地址同步到其他节点。

内部 API 对请求及响应进行 HMAC-SHA256 签名校验，覆盖正文、原始客户端来源及 DNS 数据版本，拒绝过期和重复请求。节点时钟需保持同步，允许的请求时间偏差为 30 秒。通过内部密码认证的组件可调用内部 API，Web 用户的管理员、运维和只读权限由控制器服务端执行，内部密码不下发给浏览器。修改配置文件后重启对应组件生效。

# 高可用集群

三个节点分别使用不同 `name`、监听/通告地址及数据目录，配置相同的 `internal_password`、`cluster_id` 和初始 `peers` 列表：

```yaml
cluster:
  enabled: true
  bootstrap: true
  listen: 0.0.0.0:8750
  advertise: 10.0.0.11:8750
  peers:
    - {id: backend-1, raft: "10.0.0.11:8750", api: "http://10.0.0.11:8053"}
    - {id: backend-2, raft: "10.0.0.12:8750", api: "http://10.0.0.12:8053"}
    - {id: backend-3, raft: "10.0.0.13:8750", api: "http://10.0.0.13:8053"}
```

仅新建集群时对初始成员使用相同的 bootstrap 成员列表；已有 Raft 状态的节点重启后继续使用持久化状态。加入节点使用管理 API 的成员变更能力；节点 API 地址同时维护在部署配置及控制器纳管列表中。

只有获得多数派提交的公共变更才会应用。失去多数派时停止业务写入，已有解析数据继续提供查询。暂停 DNS 服务时，心跳返回不可承接解析，API 和 Raft 继续运行，以便恢复及同步。

Raft 使用 TLS 1.3 双向证书认证并加密传输，集群信任根由 `internal_password` 与 `cluster_id` 共同建立，节点证书自动生成；不同密码或集群标识不能建立 Raft 连接。API 的 HTTPS 证书仍通过 `http.cert`、`http.key` 单独配置。各节点不共享 SQLite 文件或数据目录。

# 解析与数据管理

- 支持 A、AAAA、CNAME、TXT、MX、SRV、PTR、SOA、NS，以及同记录集多值；同记录集 TTL 一致。
- 内网区域内的不存在结果返回 NXDOMAIN 或无对应类型记录，不发送到互联网。
- 视图按来源 CIDR 列表顺序匹配；默认记录可由指定视图的同名记录覆盖。
- 条件转发优先匹配较长后缀；上游组支持 UDP、TCP、DoT、DoH，UDP 截断后回退 TCP。
- 策略支持 `allow`、`refuse`、`nxdomain`、`address`；较长后缀优先，同长度按配置顺序。
- 临时记录通过 Unix 秒时间戳 `expires_at` 设置到期时间。负责人、项目、备注及创建信息保存在每条记录的管理字段中。DNS 响应和解析版本使用解析数据。
- 后端读取旧数据时自动清除活动配置中的分类和值，把原普通备注迁入对应记录。创建前的信息缺失时留空。升级时协调更新控制器和同一集群的后端节点。
- 记录可通过 `force_resolve` 启用强制解析。当前名称及视图下匹配到已启用、未到期的强制记录时，本地未配置的类型返回空答案，已有本地类型仍正常回答。该设置不会从父域继承到其他名称。本地 CNAME 仍按其目标名称继续解析。
- 业务变更使用预期版本与唯一操作 ID，返回冲突时重新读取当前配置；同一请求重试保持相同 ID 和内容。
- 备份以带格式标识及 SHA-256 的 JSON 导出。恢复预览先校验备份，再通过正常业务变更流程提交，节点专属配置不参与覆盖。
- 重要业务审计先与业务变更同事务记录，再分批转存到审计库；接收阈值影响本节点的新管理写入，不让 DNS 查询等待审计转存。已提交的 Raft 命令始终按一致顺序应用，不因各节点本地转存进度不同而拒绝复制；从节点的积压在状态接口中单独展示。

管理接口及数据格式见 [API 说明](API.md)。

# 编译与打包

```shell
bash build.sh
bash build.sh --base-image ubuntu:resolute-20261123 --image your-registry/hmengine-dns:backend-1.0-r0
```

参数 | 功能 | 默认值
---|---|---
`--base-image` / `BASE_IMAGE` | 编译和运行基础镜像 | `ubuntu:resolute-20261123`
`--image-path` / `IMAGE_PATH` | 镜像路径 | `hazx/hmengine-dns`
`--image-tag` / `IMAGE_TAG` | 组件与版本 tag | `backend-1.0-r0`
`--image` / `IMAGE_REF` | 完整镜像引用，拆分为路径与 tag | 按上述两项组合
`--output` / `OUTPUT_DIR` | 镜像归档导出目录 | 本组件 `build.sh` 同级的 `output/`

构建上下文仅包含本目录，其中排除 `output/`。构建入口继承打包节点已导出的大小写 HTTP 代理变量。基础镜像拉取使用 Docker daemon/BuildKit 的网络与代理配置。构建代理不自动写入运行镜像。


## 镜像路径、tag 与程序版本

`build.sh` 前部可直接配置：

```shell
IMAGE_PATH=${IMAGE_PATH:-hazx/hmengine-dns}
IMAGE_TAG=${IMAGE_TAG:-backend-1.0-r0}
```

支持 `--image-path`、`--image-tag`，以及对应环境变量；也可使用 `--image` 或 `IMAGE_REF` 指定包含 tag 的完整镜像引用。命令行按出现顺序覆盖环境中的对应配置。

tag 必须符合 `backend-大版本号.小版本号-r修订版本号`。程序版本从 tag 提取并在 Docker 编译阶段注入，镜像版本标签及导出文件使用同一版本；默认归档名为 `hmengine-dns-backend-1.0-r0-<架构>.tar.gz`。

默认版本保持 `1.0-r0`，不会因构建、提交或功能修改自动递增。程序启动日志输出版本，也可用 `hmengine-dns-backend -version` 单独查询；直接从源码试编译时，可通过 `-ldflags="-X main.Version=1.0-r0"` 显式指定版本。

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
go build -o /tmp/hmengine-dns-backend .
```

race 检测需要对应平台支持及 C 编译器。试编译输出使用本组件及源码交付目录之外的路径，不在源码目录生成二进制。
