# HMengine-DNS 后端服务第三方声明 / Backend third-party notices

第三方材料沿用各自的许可和版权声明。下表对应本组件的 [go.mod](go.mod)。模块名链接至模块资料，版本号链接至该版本的完整 Go 模块源码包。下载后可用 [go.sum](go.sum) 中的 Go 模块校验和核对内容。相同的许可文本在本目录内共用一份。

Third-party materials retain their own licenses and copyright notices. The tables cover this component’s [go.mod](go.mod). Select a module name for its documentation or a version to download the corresponding Go module source archive. The Go module checksums in [go.sum](go.sum) identify the archive contents. Identical license texts share a local copy.

也可在组件目录下通过境内 Go 模块镜像获取源码。以下命令适用于 Linux 和 macOS，输出中的 `Dir` 和 `Zip` 分别指向本机源码目录与压缩包。

On Linux or macOS, you can also fetch the sources through a Go module mirror in mainland China. Run the following command from this component’s directory. The `Dir` and `Zip` fields identify the local source directory and archive.

```sh
GOPROXY=https://goproxy.cn go mod download -json
```

## 主程序依赖 / Application dependencies

本表列出 Linux amd64 和 arm64 默认构建在关闭 CGO 时选用的模块。许可列列出模块根目录的主要许可，特定文件另有声明的，详见下文。

The following modules supply packages for the default Linux amd64 and arm64 builds with CGO disabled. The license column describes the module-level terms. Additional file-specific notices follow.

| 模块 / Module | 源码 / Source ZIP | 依赖 / Dependency | 许可 / License | 原文 / Notices |
|---|---|---|---|---|
| [github.com/armon/go-metrics](https://pkg.go.dev/mod/github.com/armon/go-metrics@v0.4.1) | [v0.4.1](https://proxy.golang.org/github.com/armon/go-metrics/@v/v0.4.1.zip) | 间接 / Indirect | MIT | [LICENSE](licenses/armon-go-metrics/LICENSE.txt) |
| [github.com/dustin/go-humanize](https://pkg.go.dev/mod/github.com/dustin/go-humanize@v1.0.1) | [v1.0.1](https://proxy.golang.org/github.com/dustin/go-humanize/@v/v1.0.1.zip) | 间接 / Indirect | MIT | [LICENSE](licenses/dustin-go-humanize/LICENSE.txt) |
| [github.com/fatih/color](https://pkg.go.dev/mod/github.com/fatih/color@v1.13.0) | [v1.13.0](https://proxy.golang.org/github.com/fatih/color/@v/v1.13.0.zip) | 间接 / Indirect | MIT | [LICENSE](licenses/fatih-color/LICENSE.txt) |
| [github.com/google/uuid](https://pkg.go.dev/mod/github.com/google/uuid@v1.6.0) | [v1.6.0](https://proxy.golang.org/github.com/google/uuid/@v/v1.6.0.zip) | 间接 / Indirect | BSD-3-Clause | [LICENSE](licenses/google-uuid/LICENSE.txt) |
| [github.com/hashicorp/go-hclog](https://pkg.go.dev/mod/github.com/hashicorp/go-hclog@v1.6.2) | [v1.6.2](https://proxy.golang.org/github.com/hashicorp/go-hclog/@v/v1.6.2.zip) | 间接 / Indirect | MIT | [LICENSE](licenses/hashicorp-go-hclog/LICENSE.txt) |
| [github.com/hashicorp/go-immutable-radix](https://pkg.go.dev/mod/github.com/hashicorp/go-immutable-radix@v1.0.0) | [v1.0.0](https://proxy.golang.org/github.com/hashicorp/go-immutable-radix/@v/v1.0.0.zip) | 间接 / Indirect | MPL-2.0 | [LICENSE](licenses/hashicorp-go-immutable-radix/LICENSE.txt) |
| [github.com/hashicorp/go-metrics](https://pkg.go.dev/mod/github.com/hashicorp/go-metrics@v0.5.4) | [v0.5.4](https://proxy.golang.org/github.com/hashicorp/go-metrics/@v/v0.5.4.zip) | 间接 / Indirect | MIT | [LICENSE](licenses/hashicorp-go-metrics/LICENSE.txt) |
| [github.com/hashicorp/go-msgpack/v2](https://pkg.go.dev/mod/github.com/hashicorp/go-msgpack/v2@v2.1.2) | [v2.1.2](https://proxy.golang.org/github.com/hashicorp/go-msgpack/v2/@v/v2.1.2.zip) | 间接 / Indirect | MIT | [LICENSE](licenses/hashicorp-go-msgpack-v2/LICENSE.txt) |
| [github.com/hashicorp/golang-lru](https://pkg.go.dev/mod/github.com/hashicorp/golang-lru@v0.5.0) | [v0.5.0](https://proxy.golang.org/github.com/hashicorp/golang-lru/@v/v0.5.0.zip) | 间接 / Indirect | MPL-2.0 | [LICENSE](licenses/hashicorp-golang-lru/LICENSE.txt) |
| [github.com/hashicorp/raft](https://pkg.go.dev/mod/github.com/hashicorp/raft@v1.7.3) | [v1.7.3](https://proxy.golang.org/github.com/hashicorp/raft/@v/v1.7.3.zip) | 直接 / Direct | MPL-2.0 | [LICENSE](licenses/hashicorp-raft/LICENSE.txt) |
| [github.com/mattn/go-colorable](https://pkg.go.dev/mod/github.com/mattn/go-colorable@v0.1.12) | [v0.1.12](https://proxy.golang.org/github.com/mattn/go-colorable/@v/v0.1.12.zip) | 间接 / Indirect | MIT | [LICENSE](licenses/mattn-go-colorable/LICENSE.txt) |
| [github.com/mattn/go-isatty](https://pkg.go.dev/mod/github.com/mattn/go-isatty@v0.0.20) | [v0.0.20](https://proxy.golang.org/github.com/mattn/go-isatty/@v/v0.0.20.zip) | 间接 / Indirect | MIT | [LICENSE](licenses/mattn-go-isatty/LICENSE.txt) |
| [github.com/miekg/dns](https://pkg.go.dev/mod/github.com/miekg/dns@v1.1.68) | [v1.1.68](https://proxy.golang.org/github.com/miekg/dns/@v/v1.1.68.zip) | 直接 / Direct | BSD-3-Clause | [AUTHORS](licenses/miekg-dns/AUTHORS.txt) · [COPYRIGHT](licenses/miekg-dns/COPYRIGHT.txt) · [LICENSE](licenses/miekg-dns/LICENSE.txt) |
| [github.com/remyoudompheng/bigfft](https://pkg.go.dev/mod/github.com/remyoudompheng/bigfft@v0.0.0-20230129092748-24d4a6f8daec) | [v0.0.0-20230129092748-24d4a6f8daec](https://proxy.golang.org/github.com/remyoudompheng/bigfft/@v/v0.0.0-20230129092748-24d4a6f8daec.zip) | 间接 / Indirect | BSD-3-Clause | [LICENSE](licenses/remyoudompheng-bigfft/LICENSE.txt) |
| [go.yaml.in/yaml/v3](https://pkg.go.dev/mod/go.yaml.in/yaml/v3@v3.0.4) | [v3.0.4](https://proxy.golang.org/go.yaml.in/yaml/v3/@v/v3.0.4.zip) | 直接 / Direct | MIT AND Apache-2.0 | [LICENSE](licenses/go-yaml-v3/LICENSE.txt) · [NOTICE](licenses/go-yaml-v3/NOTICE.txt) |
| [golang.org/x/exp](https://pkg.go.dev/mod/golang.org/x/exp@v0.0.0-20250620022241-b7579e27df2b) | [v0.0.0-20250620022241-b7579e27df2b](https://proxy.golang.org/golang.org/x/exp/@v/v0.0.0-20250620022241-b7579e27df2b.zip) | 间接 / Indirect | BSD-3-Clause | [LICENSE](licenses/go/LICENSE.txt) · [PATENTS](licenses/go/PATENTS.txt) |
| [golang.org/x/net](https://pkg.go.dev/mod/golang.org/x/net@v0.41.0) | [v0.41.0](https://proxy.golang.org/golang.org/x/net/@v/v0.41.0.zip) | 直接 / Direct | BSD-3-Clause | [LICENSE](licenses/go/LICENSE.txt) · [PATENTS](licenses/go/PATENTS.txt) |
| [golang.org/x/sync](https://pkg.go.dev/mod/golang.org/x/sync@v0.15.0) | [v0.15.0](https://proxy.golang.org/golang.org/x/sync/@v/v0.15.0.zip) | 直接 / Direct | BSD-3-Clause | [LICENSE](licenses/go/LICENSE.txt) · [PATENTS](licenses/go/PATENTS.txt) |
| [golang.org/x/sys](https://pkg.go.dev/mod/golang.org/x/sys@v0.34.0) | [v0.34.0](https://proxy.golang.org/golang.org/x/sys/@v/v0.34.0.zip) | 间接 / Indirect | BSD-3-Clause | [LICENSE](licenses/go/LICENSE.txt) · [PATENTS](licenses/go/PATENTS.txt) |
| [golang.org/x/text](https://pkg.go.dev/mod/golang.org/x/text@v0.26.0) | [v0.26.0](https://proxy.golang.org/golang.org/x/text/@v/v0.26.0.zip) | 直接 / Direct | BSD-3-Clause | [LICENSE](licenses/go/LICENSE.txt) · [PATENTS](licenses/go/PATENTS.txt) |
| [modernc.org/libc](https://pkg.go.dev/mod/modernc.org/libc@v1.66.3) | [v1.66.3](https://proxy.golang.org/modernc.org/libc/@v/v1.66.3.zip) | 间接 / Indirect | BSD-3-Clause | [AUTHORS](licenses/modernc-libc/AUTHORS.txt) · [COPYRIGHT-MUSL](licenses/modernc-libc/COPYRIGHT-MUSL.txt) · [LICENSE](licenses/modernc-libc/LICENSE.txt) · [LICENSE-GO](licenses/modernc-libc/LICENSE-GO.txt) |
| [modernc.org/mathutil](https://pkg.go.dev/mod/modernc.org/mathutil@v1.7.1) | [v1.7.1](https://proxy.golang.org/modernc.org/mathutil/@v/v1.7.1.zip) | 间接 / Indirect | BSD-3-Clause | [AUTHORS](licenses/modernc-mathutil/AUTHORS.txt) · [LICENSE](licenses/modernc-mathutil/LICENSE.txt) |
| [modernc.org/memory](https://pkg.go.dev/mod/modernc.org/memory@v1.11.0) | [v1.11.0](https://proxy.golang.org/modernc.org/memory/@v/v1.11.0.zip) | 间接 / Indirect | BSD-3-Clause | [AUTHORS](licenses/modernc-memory/AUTHORS.txt) · [LICENSE](licenses/modernc-memory/LICENSE.txt) · [LICENSE-GO](licenses/modernc-memory/LICENSE-GO.txt) · [LICENSE-LOGO](licenses/modernc-memory/LICENSE-LOGO.txt) · [LICENSE-MMAP-GO](licenses/modernc-memory/LICENSE-MMAP-GO.txt) |
| [modernc.org/sqlite](https://pkg.go.dev/mod/modernc.org/sqlite@v1.38.2) | [v1.38.2](https://proxy.golang.org/modernc.org/sqlite/@v/v1.38.2.zip) | 直接 / Direct | BSD-3-Clause | [AUTHORS](licenses/modernc-sqlite/AUTHORS.txt) · [LICENSE](licenses/modernc-sqlite/LICENSE.txt) |

## 其他声明依赖 / Other declared dependencies

下列模块由 go.mod 声明，未进入上述目标的主程序包依赖图。选择其他平台、构建标签或工具时，依赖范围可能不同。

These modules appear in go.mod and fall outside the application package graph for the targets above. Other platforms, build tags or tools may select different dependencies.

| 模块 / Module | 源码 / Source ZIP | 依赖 / Dependency | 许可 / License | 原文 / Notices |
|---|---|---|---|---|
| [github.com/ncruces/go-strftime](https://pkg.go.dev/mod/github.com/ncruces/go-strftime@v0.1.9) | [v0.1.9](https://proxy.golang.org/github.com/ncruces/go-strftime/@v/v0.1.9.zip) | 间接 / Indirect | MIT | [LICENSE](licenses/ncruces-go-strftime/LICENSE.txt) |
| [golang.org/x/mod](https://pkg.go.dev/mod/golang.org/x/mod@v0.25.0) | [v0.25.0](https://proxy.golang.org/golang.org/x/mod/@v/v0.25.0.zip) | 间接 / Indirect | BSD-3-Clause | [LICENSE](licenses/go/LICENSE.txt) · [PATENTS](licenses/go/PATENTS.txt) |
| [golang.org/x/tools](https://pkg.go.dev/mod/golang.org/x/tools@v0.34.0) | [v0.34.0](https://proxy.golang.org/golang.org/x/tools/@v/v0.34.0.zip) | 间接 / Indirect | BSD-3-Clause | [LICENSE](licenses/go/LICENSE.txt) · [PATENTS](licenses/go/PATENTS.txt) |

## Go 与数据表 / Go and data tables

Go 运行时、标准库及所用的 golang.org/x 模块适用 [Go 许可](licenses/go/LICENSE.txt) 和 [专利授权](licenses/go/PATENTS.txt)。部分源码另有[文件级声明](licenses/go/NOTICES.txt)。各模块所用源码中的[补充版权信息](licenses/go/COPYRIGHTS.txt)与模块原文一并保留。Unicode 数据及生成表的相关授权见 [Unicode License v3](licenses/Unicode-3.0.txt) 和 [Unicode 使用条款](https://www.unicode.org/copyright.html)。特定数据版本另附的许可按其原文适用。

The Go runtime, standard library and listed golang.org/x modules include the [Go license](licenses/go/LICENSE.txt) and [patent grant](licenses/go/PATENTS.txt). See the [file-specific notices](licenses/go/NOTICES.txt) and [additional module copyrights](licenses/go/COPYRIGHTS.txt). For Unicode data and generated tables, see the [Unicode License v3](licenses/Unicode-3.0.txt) and [Unicode terms](https://www.unicode.org/copyright.html). Specific terms supplied with individual data releases continue to apply.

## YAML

go.yaml.in/yaml/v3 从 libyaml 移植的文件沿用 MIT 许可，其余文件采用 Apache-2.0。适用范围及原始署名见 [LICENSE](licenses/go-yaml-v3/LICENSE.txt) 和 [NOTICE](licenses/go-yaml-v3/NOTICE.txt)。本组件另附 [Apache License 2.0 全文](licenses/Apache-2.0.txt)。

The libyaml ports in go.yaml.in/yaml/v3 retain the MIT license. The remaining files use Apache-2.0. See the [file list and license notices](licenses/go-yaml-v3/LICENSE.txt), [NOTICE](licenses/go-yaml-v3/NOTICE.txt) and the [full Apache License 2.0](licenses/Apache-2.0.txt).

## HashiCorp

raft、go-immutable-radix、golang-lru 的相关文件按 MPL-2.0 授权。点击主程序依赖表中相应的版本号，即可下载与所列版本对应的完整模块源码。每个模块的许可原文随附。

The covered files in raft, go-immutable-radix and golang-lru are licensed under MPL-2.0. Click each version in the application dependencies table to download its corresponding module source code. The license for each module is included locally.

go-hclog 的 stacktrace.go 另含 [Uber 的 MIT 声明](licenses/hashicorp-go-hclog/NOTICE.txt)。

The stacktrace.go file in go-hclog also carries [Uber’s MIT notice](licenses/hashicorp-go-hclog/NOTICE.txt).

## SQLite 和相关模块 / SQLite and related modules

[SQLite 原始代码](https://www.sqlite.org/copyright.html)已由其作者贡献至公有领域。另见[原始声明](licenses/modernc-sqlite/NOTICE.txt)。modernc.org/sqlite 的 Go 代码保留[自身许可](licenses/modernc-sqlite/LICENSE.txt)。go-humanize 的 number.go 标注了[原始片段来源](licenses/dustin-go-humanize/NOTICE.txt)。

The authors of [SQLite](https://www.sqlite.org/copyright.html) dedicated the original code to the public domain. See the [original notice](licenses/modernc-sqlite/NOTICE.txt). The Go code in modernc.org/sqlite retains [its own license](licenses/modernc-sqlite/LICENSE.txt). The number.go file in go-humanize credits [its source](licenses/dustin-go-humanize/NOTICE.txt).

modernc.org/libc 的[附加声明](licenses/modernc-libc/NOTICES.txt)涵盖 int128、UUID、Linux 手册摘录及相关实现。生成的 Linux 类型和 UUID 声明保留了上游头文件的许可说明。GNU C 库声明引用 [LGPL 2.1](licenses/LGPL-2.1.txt) 或后续版本。UUID 文件中的 GCC 声明引用 [GPL 第 3 版](licenses/GPL-3.0.txt)或后续版本，并附 [GCC 运行库例外 3.1](licenses/GCC-exception-3.1.txt)。这些条款的适用范围以相应上游材料为准。

[Additional modernc.org/libc notices](licenses/modernc-libc/NOTICES.txt) cover int128, UUID, Linux manual excerpts and related code. Generated Linux type and UUID declarations retain notices from the original headers. GNU C Library notices refer to [LGPL version 2.1](licenses/LGPL-2.1.txt) or later. GCC notices in the UUID files refer to [GPL version 3](licenses/GPL-3.0.txt) or later with the [GCC Runtime Library Exception 3.1](licenses/GCC-exception-3.1.txt). These terms apply to their respective upstream materials.
