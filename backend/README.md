# HMengine-DNS 后端服务

后端解析内网域名、查询上游 DNS，并持久化公共配置和域名记录。后端可独立部署，也可组成高可用集群。

[返回项目介绍](../README.md)

以下构建与验证命令均在本目录执行。单独复制本目录即可使用其源码、依赖清单和构建入口。

# 组件版本

- 本组件版本：`1.32-r0`
- 默认镜像：`hazx/hmengine-dns:backend-1.32-r0`

- Go 语言基线为 1.25，镜像编译阶段使用基础发行版提供的 `golang-go`
- DNS 协议库：`github.com/miekg/dns v1.1.68`
- Raft：`github.com/hashicorp/raft v1.7.3`
- SQLite 驱动：`modernc.org/sqlite v1.52.0`，不依赖 CGO
- YAML：`go.yaml.in/yaml/v3 v3.0.4`
- 编译与运行基础镜像：`ubuntu:resolute-20261123`

完整依赖版本和校验值见本目录 `go.mod`、`go.sum`。

# 使用镜像

程序和运行镜像统一使用北京时间（UTC+8），无需挂载宿主机时区文件。

复制 `config.example.yaml` 为部署配置，修改节点名称、数据目录、访问网段及 `internal_password`。关联网关、后端及控制器使用相同的内部连接密码，长度为 24 至 1024 字节；示例值应替换为随机密码。

## 内部路径与端口

路径或端口 | 用途
---|---
`/etc/hmengine-dns/config.yaml` | 节点专属配置，只读挂载
`/var/lib/hmengine-dns/` | 持久化数据目录，每个节点使用独立目录
`business.db` | 公共配置、域名记录、屏蔽规则、备注和待转存审计事件
`audit.db` | 审计历史
`raft.db`、Raft 快照目录 | 集群日志、稳定状态与快照
`5353/TCP`、`5353/UDP` | 后端直接 DNS 入口
`8053/TCP` | 管理 API、DNS wire 请求、心跳和指标
`8750/TCP` | Raft 节点间通信

指标接口 `/api/metrics` 提供进程启动时间 `started_at` 和运行秒数 `uptime_seconds`。`latency_bounds_us` 是延迟桶上界（微秒），`latency_counts` 为各桶的累计次数，最后一个桶记录超过 10 秒的请求。另按本地解析和每条上游分别提供延迟指标，供控制器分类告警。

## 创建容器示例

```shell
docker run -d \
    --name dns-backend-1 \
    -v /path/to/hmengine-dns/config-backend.yaml:/etc/hmengine-dns/config.yaml:ro \
    -v /path/to/hmengine-dns/data-backend:/var/lib/hmengine-dns \
    --network host \
    --restart unless-stopped \
    hazx/hmengine-dns:backend-1.32-r0
```

示例使用宿主机网络。跨主机部署时，使用可访问的后端 API 地址。双节点只需要互通后端 API。Raft 成员还须互通 Raft 端口。

### 内部通信

模板密码仅作占位，启动前必须替换。可以用 `internal_password_file` 指定只读密码文件，同时将 `internal_password` 留空。默认基础模式支持兼容版本。增强模式要求独立的组件证书和双向 TLS。各项连接、证书、认证容量和轮换设置见[组件通信与认证](COMMUNICATION.md)。

# 配置参数

参数 | 功能说明 | 参数值 | 默认值
---|---|---|---
`name` | 唯一节点名，同时用于 Raft ID 和控制器纳管匹配 | 非空字符串 | 必填
`cluster_id` | 数据归属标识，同集群一致，独立服务分别设置 | 非空字符串 | 必填
`data_dir` | 本节点数据目录 | 可写目录 | 必填
`dns_listen` | DNS 监听地址 | IP:端口 | `0.0.0.0:5353`
`query_timeout` | 单次解析总超时 | Go 时间字符串 | `3s`
`max_upstream_queries` | 同时执行的上游查询上限，本地内存解析不占用此额度 | 正整数 | `4096`
`upstream_pool.udp_sockets` | 每个 UDP 端点的套接字数上限 | 1 至 1024 | `8`
`upstream_pool.tcp_connections` | 每个 TCP 端点的连接数上限 | 1 至 1024 | `16`
`upstream_pool.dot_connections` | 每个 DoT 端点的连接数上限 | 1 至 1024 | `16`
`upstream_pool.doh_idle_connections` | 每个 DoH 主机的空闲连接上限 | 1 至 1024 | `32`
`upstream_pool.idle_timeout` | 空闲回收时间 | 至少 1 秒 | `60s`
`upstream_pool.max_lifetime` | UDP、TCP、DoT 连接最长复用时间 | 不短于空闲时间，最多 24 小时 | `10m`
`service_checks.allowed_targets` | 允许的业务检查目标，每项为单个 IP 和端口 | 最多 4096 个 | `[]`
`service_checks.max_concurrent` | 记录集检查并发上限 | 1 至 64 | `8`
`service_checks.sync_interval` | 备节点、Raft 跟随者拉取结果的周期 | `1s` 至 `1m` | `2s`
`audit_retention` | 审计历史保留时间 | Go 时间字符串 | `720h`
`audit_max_events` | 审计历史数量清理目标，定期分批清理 | 正整数 | `100000`
`audit_max_pending` | 接收新管理写入的待转存事件阈值，达到时拒绝新变更 | 正整数 | `10000`
`storage` | 数据库连接、审计转存、巡检及磁盘保护 | [详细参数与维护步骤](STORAGE.md) | 见配置模板
`http.listen` | API 监听地址 | IP:端口 | `0.0.0.0:8053`
`http.cert` / `http.key` | HTTPS 证书与私钥 | 文件路径，同时设置 | 空
`http.allowed_cidrs` | API 来源网段 | CIDR 列表 | 内网及回环
`internal_password` | 内部 API 密码，默认也用于 Raft 组信任 | 24 至 1024 字节 | 与密码文件二选一
`cluster.enabled` | auto 模式下启用后端集群 | 布尔值 | `false`
`cluster` 传输与认证 | 实例确认、分块传输、独立 Raft 凭据及证书续期 | [参数与操作步骤](HIGH-AVAILABILITY.md) | 见配置模板
`cluster.mode` | 运行模式，auto 在启用集群后按成员数选择 | `auto`、`standalone`、`pair`、`raft` | `auto`
`cluster.primary` | 主备双方相同的初始主节点名称 | pair 模式必填 | 空
`cluster.probe_interval` | 主备相互探测间隔 | 正时间字符串 | `2s`
`cluster.probe_timeout` | 主备单次探测超时 | 正时间字符串 | `2s`
`cluster.replication_timeout` | 主备单次复制、快照分块及交接请求超时 | 正时间字符串 | `30s`
`cluster.failure_timeout` | 判定失联并进入只读的时间阈值 | 大于间隔与超时之和 | `10s`
`cluster.log_entries` | 主备保留的最近复制日志条数 | 正整数 | `1024`
`cluster.replication_warning_entries` | 主备积压条数提醒 | 正整数 | `100`
`cluster.replication_warning_time` | 最早未确认变更的积压提醒 | 至少 1ms | `30s`
`cluster.replication_max_pending` | 主备积压达到此条数暂停新增管理写入 | 正整数 | `1000`
`cluster.replication_max_delay` | 最早未确认变更超过此时限暂停新增管理写入 | 至少 1ms | `5m`
`cluster.write_timeout` | Raft 管理写入等待时限，超时须核对回执 | 1s 至 2m | `10s`
`cluster.snapshot_interval` | Raft 快照检查间隔 | 1s 至 24h | `30s`
`cluster.snapshot_threshold` | 触发快照所需的新增日志数 | 正整数 | `1024`
`cluster.trailing_logs` | 压缩日志后保留的尾部日志数 | 正整数 | `512`
`cluster.initial_voters` | Raft 首次引导使用的投票成员 ID，空时使用所有登记节点 | 至少 3 个不同的已登记 ID 或空列表 | `[]`
`cluster.bootstrap` | 对没有集群历史的节点初始化固定成员配置 | 布尔值 | `false`
`cluster.listen` | Raft 监听地址 | IP:端口 | `0.0.0.0:8750`
`cluster.advertise` | 其他节点连接本节点的地址 | IP:端口 | 空时使用监听地址
`cluster.peers` | 节点 ID、Raft 地址、管理 API 地址列表 | 见下方示例 | 空

`config.yaml` 在进程启动时读取。公共解析配置通过管理 API 持久化到业务库，不将节点名称或监听地址同步到其他节点。

内部 API 对请求及响应进行 HMAC-SHA256 签名校验，覆盖正文、原始客户端来源及 DNS 数据版本，拒绝过期和重复请求。节点时钟需保持同步，允许的请求时间偏差为 30 秒。增强模式进一步校验证书身份和组件权限。控制器服务端按 Web 用户角色授权，内部密码不下发给浏览器。修改配置文件后重启对应组件生效。

# 高可用集群

单节点使用 `standalone`。双节点使用 `pair`，三个及以上节点使用 `raft`。默认 `auto` 在 `cluster.enabled: true` 时按成员数选择。各节点使用独立数据目录。节点首次启动后，数据目录与本机名称、集群标识及模式绑定。换机、替换成员及灾难恢复参见[高可用运维](HIGH-AVAILABILITY.md)。

双节点在双方配置相同的 `primary` 和完整 `peers` 列表，`peers` 中的 `api` 为各自可访问的管理接口地址。网关和控制器的 `backends` 列表也需配置双方地址。主节点本地持久化变更后返回成功，备节点异步复制，两个节点均提供 DNS 解析。判定对端失联后停止管理写入，保留现有解析能力。重连后先恢复可追平的日志或快照，数据一致后恢复最后确认的主备关系。

无法自动确认一致性时，在控制器「节点管理」中选择保留数据的节点，预览后执行「设为主节点」。双方在线后才能交接，目标节点的业务数据将覆盖另一节点，覆盖前的快照保存在各节点数据目录的 `recovery/`，审计历史分别保留。切换中断后由后端继续恢复，完成一致性检查后开放主节点写入。

主备探测和数据复制独立执行。积压达到任一提醒阈值时告警，达到任一保护阈值时暂停新增管理写入，追平并核实角色后恢复。没有待复制变更时不会因长时间没有写入而触发保护。异步复制期间，备节点可能返回较早的解析数据。主节点永久损坏时，尚未复制的已确认修改可能丢失。

双节点配置示例如下，分别设置各节点的 `name` 和 `data_dir`，双方的 `cluster` 配置一致。

```yaml
cluster:
  mode: pair
  enabled: true
  primary: backend-1
  peers:
    - {id: backend-1, api: "http://10.0.0.11:8053"}
    - {id: backend-2, api: "http://10.0.0.12:8053"}
```

Raft 部署示例如下。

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

仅新建集群时在初始投票节点使用相同的引导列表，完成选举后将 `bootstrap` 设为 `false`。其他节点必须关闭引导。新增节点先登记到所有后端的成员目录和控制器纳管列表，再执行成员变更。已有节点按持久化的成员配置恢复，编辑目录本身不会加票或减票。

只有获得多数派提交的公共变更才会应用。失去多数派时停止业务写入，已有解析数据继续提供查询。暂停 DNS 服务时，心跳返回不可承接解析，API 和 Raft 继续运行，以便恢复及同步。

Raft 使用 TLS 1.3 双向证书认证并加密传输，默认以内部密码与 `cluster_id` 建立集群信任根，可另用独立的后端凭据。节点证书自动生成和续期。详见[高可用运维](HIGH-AVAILABILITY.md)。API 的 HTTPS 证书仍通过 `http.cert`、`http.key` 单独配置。各节点不共享 SQLite 文件或数据目录。

# 节点维护

控制器中的「重载」重新读取本节点业务库并发布解析索引，适用于主节点和只读副本。「暂停」停止承接 DNS 请求，管理 API 和集群同步保持运行。普通暂停为进程状态，重启后解除。维护模式将原因、预计结束时间和自动恢复选择保存到数据目录的 `maintenance.json`，重启后沿用。自动恢复由本节点按时执行，无需控制器在线。暂停不会主动交接主备。

节点状态包含程序摘要、解析索引版本、加载时间和规则数量。运行指标中，`slots_used` 和 `slots_limit` 表示上游请求并发占用及上限。

# 解析与数据管理

支持 A、AAAA、CNAME、TXT、MX、SRV、PTR、SOA 和 NS 记录。内网区域由本地解析，解析视图可按客户端来源返回不同结果。条件转发按域名后缀选择上游组，上游支持 UDP、TCP、DoT 和 DoH。

域名屏蔽在来源检查后执行。优先采用更具体的名称，同一名称下精确匹配或仅子域名优先于本域及子域名，相同模式优先采用指定视图。命中屏蔽时返回 `NXDOMAIN`，负缓存 TTL 最长 30 秒。精确放行只豁免当前名称，访问策略和 CNAME 目标仍单独检查。规则、分类、来源、导入批次及回收站参与集群同步和全局备份。

后端按查询实际依赖的记录、来源规则、域名策略、屏蔽和放行例外限制 TTL。临时记录遮挡的通配或继承关系以及手动 SOA 的有效期也会影响缓存。网关通过[签名解析回执](API.md#解析引擎与记录集)取得最早业务截止时间，后端全部失联时也不能超过此期限。

[访问策略](API.md#访问策略)在来源检查、视图选择和域名屏蔽之后匹配域名规则。允许时继续正常解析，指定上游组只影响需要转发的查询。规则与来源默认动作保存在业务库中。请将所有接入的网关和同组后端升级至支持策略快照的版本后再启用新规则。

每个上游组可设置首选与备用列表，两级分别轮询。首选全部失败或达到阶段超时后查询备用，下一次查询重新优先首选。上游组参数通过控制器或管理 API 配置，随公共业务数据同步。

参数 | 用途 | 默认值
---|---|---
`servers` | 首选上游地址，每组 1 至 32 项 | default 初始使用阿里云 DNS
`fallback_servers` | 备用上游地址，最多 32 项 | `[]`
`primary_timeout` | 配有备用时的首选阶段超时 | `2s`
`server_timeout` | 首选单次超时 | 双层组 `1s`，单层组空值使用总查询超时
`fallback_server_timeout` | 备用单次超时 | `300ms`

`default` 组用于未匹配条件转发的请求，须保留并启用。每组至少启用一个首选地址。停用地址后保留配置，跳过轮询。更名时同步修改转发引用。查询按最长域名后缀选组，新建同后缀规则时指定视图优先。权威区域内不存在的名称由本地应答，CNAME 链中的目标逐跳检查所属区域。

各超时字段可填写 `1s`、`300ms` 等正时间字符串。查询共同受 `query_timeout` 限制，首选阶段最多使用剩余时间的三分之二，为备用留出时间。`NXDOMAIN` 和正常空答案会直接返回。连接、协议错误及 `SERVFAIL`、`REFUSED` 会尝试其他上游。

在「上游与转发 → 引导 DNS」配置加密上游域名使用的独立解析服务器。默认使用 `udp://223.5.5.5:53` 和 `udp://119.29.29.29:53`，部署时请确保后端能直接访问所选服务器，避免填写指向自身网关的地址。引导列表保存在公共配置中，各节点独立轮询、故障切换和缓存，不依赖系统 DNS。缓存按应答 TTL 刷新，刷新失败时最多沿用过期地址 5 分钟，TLS 仍校验上游证书。DoH 支持 HTTP/2 和 HTTP/1.1，按协商结果复用连接。

公共配置、域名记录和常用记录通过管理接口维护，支持备份和恢复。常用记录按 ID 关联，可设置名称。管理接口按需建立关联索引，变更记录值、迁移关联和合并时统一校验并原子提交。解析请求直接读取已展开的记录值。使用常用记录前，请确保同组后端及控制器都支持该功能。节点专属配置由各节点的 `config.yaml` 管理。操作审计保存在独立数据库中。记录查询按条件全量筛选、排序后分页，编辑与批量操作按业务版本校验并原子提交。单条记录的历史恢复范围取决于本节点的审计保留策略。

管理接口及数据格式见 [API 说明](API.md)。

## 多地址记录集与健康检查

同一视图、名称和类型的 A 或 AAAA 记录共享响应顺序和健康检查设置。默认保持固定顺序，关闭探测。可在「域名与记录 → 记录详情 → 记录集设置」调整。常用记录关联继续展开为实际记录值。

在各后端 `config.yaml` 的 `service_checks.allowed_targets` 中逐个填写允许访问的业务目标，例如 `"192.0.2.20:443"`、`"[2001:db8::20]:443"`。先完成各节点授权和配置加载，再在控制器启用 TCP、HTTP 或 HTTPS 检查。检查不经代理，不跟随跳转，HTTP 使用 GET 且仅接受 2xx，HTTPS 校验证书。通配名称使用目标 IP 验证。

主节点定时检查并向同组成员提供结果。成员按业务版本与目标身份复核后更新内存状态。连续失败摘除、连续成功恢复，全部异常默认保留所有有效地址，也可选 `SERVFAIL`。结果变化随心跳传播，已在客户端缓存的答案受原 TTL 影响。检查结果不写入公共配置，不改变网关对 DNS 后端的健康判断。

## 解析诊断

控制器可以选择主节点、备节点或独立后端，按模拟客户端地址核对视图与规则。真实查询使用独立的上游连接、引导缓存和轮询游标，展示逐次尝试、主备上游切换及 UDP 截断后的 TCP 重试。离线推演使用当前已加载的解析索引，在请求上游前停止。每个后端同时处理最多 3 个诊断请求，接口说明见 [API.md](API.md#解析诊断)。

## 解析视图

视图按原始客户端 IP 和配置顺序匹配，首次命中即停止。例如研发网 `10.42.0.0/16` 应排在办公网 `10.0.0.0/8` 之前，否则该研发网段的请求会先进入办公网视图。已允许但未命中任何启用视图的来源进入默认视图。停用后保留关联配置，原先的客户端继续匹配后续视图。

同名精确记录优先采用指定视图的记录集合。没有同名专属记录时可继承默认记录。有专属 A 记录时不会再单独补入同名的默认 AAAA，缺失类型按权威区域、强制解析及转发配置处理。访问策略、条件转发、区域和域名屏蔽未指定视图时适用于所有视图。

视图和来源规则随公共配置同步。建议使用[视图接口](API.md#解析视图)预览调整后的实际地址范围，在同一笔变更中迁移关联。调整列表显示顺序不会改变匹配顺序。

## 权威区域与反向解析

只需要覆盖个别主机时，直接添加域名记录。创建权威区域会接管本域和子域的解析，未配置的名称返回 `NXDOMAIN`，已有名称缺少所查类型时返回空答案。按最长域名后缀匹配，同名时指定视图优先，区域视图留空表示所有视图。停用或删除区域会保留域名记录，缺失项可能重新转发至上游。

区域可设置 SOA 参数及多个 NS。自动 SOA 序列号随解析版本更新，刷新、重试、过期和负缓存时间默认分别为 3600、600、86400、30 秒。已有手动 SOA 同时用于正查和负应答。NS 须填写实际可用的服务器域名。

反向区域可使用按字节对齐的 IPv4 网段或按半字节对齐的 IPv6 网段。例如 `192.168.10.0/24` 对应 `10.168.192.in-addr.arpa.`。创建 A 或 AAAA 记录时可选择联动 PTR，系统只修改该记录创建的关联项。详见[解析区域 API](API.md#解析区域)。

## 全局备份恢复

在控制器选择管理对象后从可写主节点导出业务快照。恢复前请确认所有成员支持安全恢复接口且已同步。主备模式自动对超过常规单次请求上限的恢复日志进行分块传输，接收端校验后应用。最终业务快照按兼容备份格式编码后不得超过 8 MB 减 1 KB，容量不足或校验失败会阻止提交。部署资料及恢复步骤见[控制器说明](../controller/README.md#恢复与灾难恢复)。

## 记录恢复与审计

每个节点独占数据目录。首次打开旧格式数据库前会保存迁移副本，请预留磁盘空间。数据库备份、离线恢复和监控见[后端存储维护](STORAGE.md)。

删除的域名记录和被删除或合并的常用记录分别进入各自的回收站。两个保留期限默认均为 30 天，可在控制器相应栏目独立调整。过期快照不提供恢复，由可写主节点定期清理。回收站与保留设置参与同步和全局备份，不参与 DNS 查询。

控制器可通过[审计接口](API.md#备份与审计)检索当前节点的业务变更和本地操作。后端将业务变更和审计依据写入同一事务，后台转入 `audit.db`。首次建立摘要索引会分批读取保留的历史，启动时间受历史规模及磁盘性能影响。主备快照带入有相应操作回执的业务审计，节点本地操作独立保留。全局配置备份不包含完整审计库。

域名及常用记录历史分别按记录 ID 建立索引，查询时合并待转存事件及审计库中仍保留的事件。首次建立索引会读取已有审计记录。集群各后端应运行支持相同业务数据格式的版本。

## 联合查询与检查

控制器使用后端的[管理查询接口](API.md#联合查询)执行全局搜索、关联查询和配置检查。查询索引按业务快照复用，检查只读当前管理对象的配置。正常解析不依赖管理索引。

# 编译与打包

```shell
bash build.sh
bash build.sh --base-image ubuntu:resolute-20261123 --image your-registry/hmengine-dns:backend-1.32-r0
```

参数 | 功能 | 默认值
---|---|---
`--base-image` / `BASE_IMAGE` | 编译和运行基础镜像 | `ubuntu:resolute-20261123`
`--image-path` / `IMAGE_PATH` | 镜像路径 | `hazx/hmengine-dns`
`--image-tag` / `IMAGE_TAG` | 组件与版本 tag | `backend-1.32-r0`
`--image` / `IMAGE_REF` | 完整镜像引用，拆分为路径与 tag | 按上述两项组合
`--source-url` / `SOURCE_URL` | 本次构建的公开源码地址 | 空，按 Git 状态判断
`--output` / `OUTPUT_DIR` | 镜像、源码及清单导出目录 | 本组件 `build.sh` 同级的 `output/`

构建上下文仅包含本目录，其中排除 `output/`。构建入口继承打包节点已导出的大小写 HTTP 代理变量。基础镜像拉取使用 Docker daemon/BuildKit 的网络与代理配置。构建代理不自动写入运行镜像。


## 镜像路径、tag 与程序版本

`build.sh` 前部可直接配置：

```shell
IMAGE_PATH=${IMAGE_PATH:-hazx/hmengine-dns}
IMAGE_TAG=${IMAGE_TAG:-backend-1.32-r0}
```

支持 `--image-path`、`--image-tag`，以及对应环境变量；也可使用 `--image` 或 `IMAGE_REF` 指定包含 tag 的完整镜像引用。命令行按出现顺序覆盖环境中的对应配置。

tag 必须符合 `backend-大版本号.小版本号-r修订版本号`。程序版本从 tag 提取并在 Docker 编译阶段注入，镜像版本标签及导出文件使用同一版本；默认归档名为 `hmengine-dns-backend-1.32-r0-<架构>.tar.gz`。

默认版本保持 `1.32-r0`，不会因构建、提交或功能修改自动递增。程序启动日志输出版本，也可用 `hmengine-dns-backend -version` 单独查询；直接从源码试编译时，可通过 `-ldflags="-X main.Version=1.32-r0"` 显式指定版本。

## 源码归档与构建清单

在 Linux 上使用 Bash、Docker BuildKit、GNU tar、gzip 和 GNU coreutils。`build.sh` 将 `.dockerignore` 中逐项列出的文件打包，以同一份快照构建镜像。新增源码或随附文件时，请同步维护清单。不要将真实配置、密钥或备份写入交付文件。

每次构建在输出目录生成以下配套文件。

- `hmengine-dns-backend-1.32-r0-<架构>.tar.gz` 为 Docker 镜像，可交给 `docker load`。
- `hmengine-dns-backend-1.32-r0-source-<SHA256>.tar.gz` 为组件源码，解压后可在该目录运行 `bash build.sh`。
- `hmengine-dns-backend-1.32-r0-<架构>-build.json` 记录镜像 ID、源码信息、构建时间和两份归档的 SHA-256。重新构建相同 tag 会更新镜像归档和清单，可按 `source_digest` 区分源码。

`SOURCE_URL` 默认留空，也可在构建时指定用户可访问的 HTTP(S) 源码地址，命令行参数优先。该地址会公开显示，请使用固定版本的地址，不含账号、密码、查询参数或片段。

```shell
bash build.sh --source-url https://example.org/releases/backend-1.32-r0/source/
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
docker run --rm hazx/hmengine-dns:backend-1.32-r0 -about
```

用 `-version` 仅查看版本，`-build-info` 输出构建信息 JSON，`-license` 输出许可正文，`-notices` 输出第三方声明和许可材料，`-source` 查看源码获取方式。以上命令均支持双连字符，无需配置文件，不启动服务。

镜像内的 `/usr/share/doc/hmengine-dns/` 包含 [版权信息](COPYRIGHT)、[授权说明](LICENSING.md)、`LICENSE`、第三方声明、`licenses/` 和 `BUILD-INFO.json`，无需挂载。

`io.hmengine.dns.project-license` 标明项目原创部分的许可。`org.opencontainers.image.licenses` 汇总应用及所用 Go 模块的主要许可。文件级附加条款、例外和基础系统包的许可见各自声明。

# 验证方法

```shell
go test ./...
go vet ./...
go test -race ./...
go build -o /tmp/hmengine-dns-backend .
```

race 检测需要对应平台支持及 C 编译器。试编译输出使用本组件及源码交付目录之外的路径，不在源码目录生成二进制。

# 开源协议 / License

Copyright © 2026-2027 Hazx

本组件的原创部分采用 [AGPL-3.0-only](LICENSE)。第三方材料保留各自许可。

Original portions of this component are licensed under [AGPL-3.0-only](LICENSE). Third-party materials retain their own licenses.

[第三方声明 / Third-party notices](THIRD-PARTY-NOTICES.md) · [商业授权咨询 / Commercial licensing](mailto:hazx632823367@gmail.com)
