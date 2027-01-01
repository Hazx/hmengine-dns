# HMengine-DNS

HMengine-DNS 是用于内网的 DNS 解析与管理系统，提供互联网 DNS 转发、缓存加速、内网域名管理、后端高可用和 Web 运维管理。

双节点主备、Raft 集群部署、成员替换与故障恢复请参阅[高可用运维](backend/HIGH-AVAILABILITY.md)。

# 项目组成

模块 | 用途 | 模块说明
---|---|---
gateway | 接收客户端 DNS 查询，提供缓存和请求转发 | [网关说明](gateway/README.md)
backend | 处理 DNS 解析，保存公共配置与域名记录，支持高可用 | [后端说明](backend/README.md)
controller | 提供 Web 管理台，配置解析规则并监控节点 | [控制器说明](controller/README.md)

三个组件均为自包含的独立 Go 项目，各自提供源码、`go.mod`、`go.sum`、配置示例、Dockerfile 和 `build.sh`。可单独复制任一组件目录进行测试、编译和镜像构建，不依赖本仓库其他组件或根目录的构建文件。

部署时将组件目录的 `config.example.yaml` 复制为 `config.yaml`，按中文注释填写必填项。模板列出各组件的配置项及默认值，空列表的成员字段以注释示例提供。

# 项目说明

先部署后端，再部署网关和控制器。将客户端的 DNS 服务器地址指向网关，网关默认监听 `53/TCP` 和 `53/UDP`。网关及控制器填写可访问的后端 API 地址，控制器也可纳管网关。相互连接的组件使用一致的内部凭据，内置 `admin` 的密码由控制器单独配置。两者均可使用只读密码文件。

部署时请分别挂载各节点的独立数据目录。网关只保存实例标识，DNS 缓存仍在内存中。内网 CA、组件授权、双向 TLS 和滚动轮换见[组件通信与认证](backend/COMMUNICATION.md)。

在控制器的「访问策略」中设置客户端来源、域名匹配规则和默认动作。新部署默认允许所有来源。控制器离线期间，网关和后端继续使用已生效的配置提供解析。

各组件默认基于 `ubuntu:resolute-20261123` 构建 Docker 镜像，基础镜像可由对应 `build.sh` 配置。镜像名称通过 `--image` 指定，构建及部署方法见各模块说明。

镜像构建默认使用清华 Ubuntu 软件包镜像和阿里云 Go 模块镜像，保留 APT 签名和 Go 模块校验。Go 模块镜像可在各组件的 `build.sh` 前部配置。

镜像归档、对应源码包及构建清单默认导出至各组件 `build.sh` 同级的 `output/`。可通过 `OUTPUT_DIR` 或 `--output` 配置导出位置。默认输出目录排除在 Git 和 Docker 构建上下文之外。

# 镜像与版本

各组件分别维护版本，共用镜像路径 `hazx/hmengine-dns`。

组件 | 默认镜像
---|---
gateway | `hazx/hmengine-dns:gateway-1.14-r0`
backend | `hazx/hmengine-dns:backend-1.30-r0`
controller | `hazx/hmengine-dns:controller-1.57-r0`

镜像路径和 tag 在各组件的 `build.sh` 前部配置。启动日志显示版本、版权和项目许可。用 `docker run --rm <镜像引用> -about` 可直接查看构建信息，无需挂载配置。

登录页的「开源许可与源码」和侧栏底部的「关于」均可查阅控制器授权材料。登录后，在「节点管理」的详情中可查看对应网关或后端的材料。构建时可用 `--source-url` 指定 `-source` 命令和构建信息中的源码地址。发布时请将镜像与对应源码一起提供，按构建清单中的摘要核对同版本的不同构建。

# 开源协议 / License

Copyright © 2026-2027 Hazx

HMengine-DNS 的原创部分采用 [GNU AGPL 第 3 版（仅限第 3 版）](LICENSE)。如需其他许可条款，请联系 [hazx632823367@gmail.com](mailto:hazx632823367@gmail.com)。

Original portions of HMengine-DNS are licensed under [AGPL-3.0-only](LICENSE). Contact the rights holder at the address above for separate commercial terms.

[授权说明 / Licensing](LICENSING.md) · [版权 / Copyright](COPYRIGHT) · [第三方声明 / Third-party notices](THIRD-PARTY-NOTICES.md) · [贡献政策 / Contributing](CONTRIBUTING.md) · [安全反馈 / Security](SECURITY.md)
