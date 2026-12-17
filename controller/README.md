# HMengine-DNS 控制器

本目录提供独立的 Go 管理服务与内嵌 Web 页面。浏览器只访问控制器 API，控制器连接全部纳管节点，自动发现 master 并路由公共配置写入。

[返回项目介绍](../README.md)

以下构建与验证命令均在本目录执行。Web 静态资源通过 Go embed 打包，无需 Node.js 参与镜像构建；本目录单独复制后即可测试和构建。

# 组件版本

- 本组件版本：`1.0-r0`
- 默认镜像：`hazx/hmengine-dns:controller-1.0-r0`

- Go 语言基线：1.24
- DNS 协议库：`github.com/miekg/dns v1.1.68`，用于解析诊断
- YAML：`go.yaml.in/yaml/v3 v3.0.4`
- 密码处理：`golang.org/x/crypto` bcrypt，版本见 `go.mod`
- 编译与运行基础镜像：`ubuntu:resolute-20261123`

依赖版本和校验值由本组件 `go.mod`、`go.sum` 独立维护，不依赖后端的 Go 模块、SQLite 或 Raft 依赖。

# 使用镜像

复制 `config.example.yaml` 为部署配置，填写所有后端和网关的名称、API 地址，设置与这些节点一致的 `internal_password`，并通过 `admin_password` 配置内置管理员的登录密码。后端名称需与后端自身 `name` 一致，便于 master 发现和连接。

```shell
docker run -d \
    --name dns-controller-1 \
    -v /path/to/hmengine-dns/config-controller.yaml:/etc/hmengine-dns/config.yaml:ro \
    --network host \
    --restart unless-stopped \
    hazx/hmengine-dns:controller-1.0-r0
```

默认通过 `http://服务器地址:8080` 登录。需要 HTTPS 时配置 `http.cert`、`http.key` 并挂载相应文件。

路径或端口 | 用途
---|---
`/etc/hmengine-dns/config.yaml` | 控制器独立配置
`8080/TCP` | Web 页面与控制器 API

# 配置参数

参数 | 功能说明 | 参数值 | 默认值
---|---|---|---
`platform_remark` | 平台备注 | 字符串 | 空，标题为 `HMengine-DNS`
`history_retention` | 指标历史保留时间 | 时间字符串 | `6h`
`collect_interval` | 指标与节点状态采集间隔 | 至少 `1s` | `10s`
`error_rate_threshold` | 区间 DNS 错误率告警阈值 | 0 至 1 的小数 | `0.05`
`latency_alert_ms` | 累计 P95 延迟区间上界告警阈值 | 毫秒 | `250`
`http.listen` | 页面与 API 监听地址 | IP:端口 | `0.0.0.0:8080`
`http.cert` / `http.key` | HTTPS 证书与私钥 | 文件路径 | 空
`http.allowed_cidrs` | 允许访问平台的来源网段 | CIDR 列表 | 内网及回环
`backends` | 所有纳管后端，包含名称、URL | 节点列表 | 必填
`gateways` | 所有纳管网关，包含名称、URL | 节点列表 | 空
`internal_password` | 与纳管网关、后端一致的内部连接密码 | 24 至 1024 字节 | 必填
`admin_password` | 内置 admin 账户的登录密码 | 12 至 72 字节 | 必填
`session_idle_timeout` | 登录后无操作的超时时长 | 至少 `1s`，可使用 `30m`、`24h` 等时长 | `72h`（3 天）
`users` | 其他平台用户、角色和密码来源，不包含内置 admin | 用户列表 | 空


例如 `platform_remark: 上海机房` 时，浏览器标签页标题为 `HMengine-DNS（上海机房）`，登录页和侧栏的副标题均显示 `上海机房`。备注为空时，两个副标题均显示「网络基础设施」。管理子页面的页眉显示各自的页面标题。平台备注在进程启动时读取，由各控制器分别维护。

# 用户与权限

内置账户名固定为 `admin`，密码由本控制器 `config.yaml` 的 `admin_password` 配置，启动时生成 bcrypt 哈希。网页和管理 API 不提供修改、重命名或删除该账户的入口；修改密码须编辑配置文件并重启控制器，原进程会话随重启失效。`users` 中不允许重复定义 admin（不区分大小写）。

```yaml
internal_password: "replace-with-one-shared-internal-password"
admin_password: "replace-with-your-admin-password"
users: []
```

控制器自动签名内部 API 请求并校验节点响应，内部密码不发送给浏览器。浏览器登录继续使用会话 Cookie，与组件间认证分别处理。

角色 | 权限
---|---
`admin` | 查看、修改公共配置、备份恢复及节点操作
`operator` | 查看及节点刷新、暂停、恢复、缓存清理
`readonly` | 只读查看与解析诊断

其他用户的密码可以通过 `password_env` 指定环境变量，也可通过 `password_hash` 保存 bcrypt 哈希。环境变量密码至少 12 字符。生成哈希的方式：

```shell
docker run --rm \
    -e HM_DNS_PASSWORD=替换为至少12字符的密码 \
    hazx/hmengine-dns:controller-1.0-r0 -hash-password
```

将结果填入用户的 `password_hash`，不同时设置 `password_env`。登录使用 HttpOnly、SameSite=Strict 会话 Cookie，HTTPS 下增加 Secure。服务端检查角色，修改请求执行来源和内容类型检查。

所有管理平台账号默认在连续 `72h`（3 天）未操作后退出。点击、键盘输入等主动操作会重新计时，页面自动刷新和指标轮询不会续期。会话到期后，需要重新登录。修改控制器配置中的 `session_idle_timeout` 并重启后生效。

# 管理功能

在「上游与转发 → 允许查询的来源网段」中每行输入一个客户端 CIDR。配置随公共数据保存在后端，网关在后续心跳同步后应用到转发与缓存查询。空列表允许所有来源。

- 总览显示节点状态、请求速率、缓存、延迟及最近事件。节点状态表显示网关和后端的程序版本，版本未采集到时显示 `—`。
- 域名记录独立配置负责人、项目和备注，表单中的三个字段均默认一行高，可拖拽增高。支持按域名、记录内容与管理字段搜索。
- 「选择列」设置保存在当前浏览器，默认显示域名、视图、类型、记录、TTL 和状态。域名、类型、记录、状态为必选列。可增选负责人、项目、备注、操作员、创建时间和修改时间，单条记录操作位于域名列菜单。操作员显示创建记录的账号，创建信息缺失时显示「—」。
- 域名记录卡片底部常驻分页栏。每页可显示 25、50、100 或 200 条，默认 25 条，浏览器会记住所选条数。输入页码后按 Enter 跳转。「全选」作用于当前页，跨页勾选可用于导出和批量操作。
- 新增和编辑记录的类型下拉列表提供 A、AAAA、CNAME、TXT、MX、SRV、PTR、SOA、NS。新增默认选择 A，编辑时预选当前类型。
- 在列表左侧勾选记录后，可以批量启用、停用或删除。批量窗口显示已选总数，按住对应按钮 3 秒执行。导出文件采用 `hmengine-dns-records/2`，包含记录及其管理字段。勾选时导出所选记录，未勾选时导出全部。
- 导入记录会预览新增、覆盖、停用和 TTL 调整。域名、视图、类型和标准化后的解析值相同才覆盖同一条记录。CNAME 互斥冲突中的旧记录会停用并保留，同一记录集的启用记录使用导入 TTL。文件自身存在相互冲突的记录时，整批校验失败。导入 `hmengine-dns-records/1` 时兼容旧版普通备注，清除旧分类值。覆盖时保留本地创建信息，新增记录的操作员为执行导入的账号。
- 每条记录可在编辑时启用「强制解析」，默认关闭。例如给内网 A 记录开启后，同一名称缺少本地 AAAA 时会返回空答案，已有本地 AAAA 仍正常返回。
- 区域、上游组、条件转发、解析视图和访问策略通过管理页面维护，保存前校验并预览变更。
- 公共配置变更附带预期版本和唯一操作 ID，防止多个管理员或控制器覆盖彼此的更新；写入仅发送至已纳管的 master。
- 节点本地刷新、暂停和恢复直接发送至目标后端，不要求目标为 master。网关缓存也分别管理。
- 节点管理页显示各网关的缓存计费用量、预算、条数及累计容量淘汰次数。容量以 `MB`、`GB` 显示，按 1024 进位。
- 打开节点管理页后，节点状态表和「更新于」时间每 10 秒自动更新。缓存详情和批量操作结果可在自动刷新期间继续查看。
- 解析诊断可指定后端、域名、类型及模拟客户端来源，查看耗时、响应码与 DNS 响应。
- 审计按目标节点查询，包含操作人、时间、变更和执行结果。重要业务审计由后端持久化，不依赖控制器内存。
- 备份包含公共配置、域名记录和记录管理字段。恢复时选择 JSON 文件，点击「校验并预览」核验格式和 SHA-256，再查看新增、修改和删除摘要并确认恢复。预览后公共配置版本发生变化时，需要重新预览。

# 指标与离线行为

每节点最多保留 10000 个采样点，纳管总节点数最多 256；通过保留时长与采样间隔控制容量。最近事件最多保留 1000 条。

QPS 根据相邻成功采样的请求计数差值计算；进程计数重置、采集失败和相邻采样间隔为零时，不计算无效速率。延迟直方图展示累计分布及分位数区间上界，超出最大有限区间的结果不伪造有限上界。

多个控制器独立采集和管理。全部控制器离线时，网关及后端继续正常解析、心跳、选举和同步；恢复后从新采样开始记录历史。

# 编译与打包

```shell
bash build.sh
bash build.sh --base-image ubuntu:resolute-20261123 --image your-registry/hmengine-dns:controller-1.0-r0
```

支持 `--base-image`、`--image-path`、`--image-tag`、`--image`、`--output`，以及对应的 `BASE_IMAGE`、`IMAGE_PATH`、`IMAGE_TAG`、`IMAGE_REF`、`OUTPUT_DIR` 环境变量。默认镜像为 `hazx/hmengine-dns:controller-1.0-r0`，归档默认导出至本组件 `build.sh` 同级的 `output/`。Docker 上下文只使用本目录，其中排除 `output/`。

构建阶段继承打包节点的大小写 HTTP 代理环境变量；基础镜像拉取由 Docker daemon/BuildKit 配置控制，构建代理不自动进入运行容器。


## 镜像路径、tag 与程序版本

`build.sh` 前部可直接配置：

```shell
IMAGE_PATH=${IMAGE_PATH:-hazx/hmengine-dns}
IMAGE_TAG=${IMAGE_TAG:-controller-1.0-r0}
```

支持 `--image-path`、`--image-tag`，以及对应环境变量；也可使用 `--image` 或 `IMAGE_REF` 指定包含 tag 的完整镜像引用。命令行按出现顺序覆盖环境中的对应配置。

tag 必须符合 `controller-大版本号.小版本号-r修订版本号`。程序版本从 tag 提取并在 Docker 编译阶段注入，镜像版本标签及导出文件使用同一版本；默认归档名为 `hmengine-dns-controller-1.0-r0-<架构>.tar.gz`。

默认版本保持 `1.0-r0`，不会因构建、提交或功能修改自动递增。程序启动日志输出版本，也可用 `hmengine-dns-controller -version` 单独查询；直接从源码试编译时，可通过 `-ldflags="-X main.Version=1.0-r0"` 显式指定版本。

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
go build -o /tmp/hmengine-dns-controller .
```

试编译输出放在源码目录之外。race 检测需要对应平台支持及 C 编译器。
