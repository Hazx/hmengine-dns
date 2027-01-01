# HMengine-DNS 网关第三方声明 / Gateway third-party notices

第三方材料沿用各自的许可和版权声明。下表对应本组件的 [go.mod](go.mod)。模块名链接至模块资料，版本号链接至该版本的完整 Go 模块源码包。下载后可用 [go.sum](go.sum) 中的 Go 模块校验和核对内容。相同的许可文本在本目录内共用一份。

Third-party materials retain their own licenses and copyright notices. The tables cover this component’s [go.mod](go.mod). Select a module name for its documentation or a version to download the corresponding Go module source archive. The Go module checksums in [go.sum](go.sum) identify the archive contents. Identical license texts share a local copy.

也可在组件目录下通过境内 Go 模块镜像获取源码。以下命令适用于 Linux 和 macOS，输出中的 `Dir` 和 `Zip` 分别指向本机源码目录与压缩包。

On Linux or macOS, you can also fetch the sources through a Go module mirror in mainland China. Run the following command from this component’s directory. The `Dir` and `Zip` fields identify the local source directory and archive.

```sh
GOPROXY=https://mirrors.aliyun.com/goproxy/ go mod download -json
```

## 主程序依赖 / Application dependencies

本表列出 Linux amd64 和 arm64 默认构建在关闭 CGO 时选用的模块。许可列列出模块根目录的主要许可，特定文件另有声明的，详见下文。

The following modules supply packages for the default Linux amd64 and arm64 builds with CGO disabled. The license column describes the module-level terms. Additional file-specific notices follow.

| 模块 / Module | 源码 / Source ZIP | 依赖 / Dependency | 许可 / License | 原文 / Notices |
|---|---|---|---|---|
| [github.com/miekg/dns](https://pkg.go.dev/mod/github.com/miekg/dns@v1.1.68) | [v1.1.68](https://proxy.golang.org/github.com/miekg/dns/@v/v1.1.68.zip) | 直接 / Direct | BSD-3-Clause | [AUTHORS](licenses/miekg-dns/AUTHORS.txt) · [COPYRIGHT](licenses/miekg-dns/COPYRIGHT.txt) · [LICENSE](licenses/miekg-dns/LICENSE.txt) |
| [go.yaml.in/yaml/v3](https://pkg.go.dev/mod/go.yaml.in/yaml/v3@v3.0.4) | [v3.0.4](https://proxy.golang.org/go.yaml.in/yaml/v3/@v/v3.0.4.zip) | 直接 / Direct | MIT AND Apache-2.0 | [LICENSE](licenses/go-yaml-v3/LICENSE.txt) · [NOTICE](licenses/go-yaml-v3/NOTICE.txt) |
| [golang.org/x/net](https://pkg.go.dev/mod/golang.org/x/net@v0.40.0) | [v0.40.0](https://proxy.golang.org/golang.org/x/net/@v/v0.40.0.zip) | 间接 / Indirect | BSD-3-Clause | [LICENSE](licenses/go/LICENSE.txt) · [PATENTS](licenses/go/PATENTS.txt) |
| [golang.org/x/sync](https://pkg.go.dev/mod/golang.org/x/sync@v0.15.0) | [v0.15.0](https://proxy.golang.org/golang.org/x/sync/@v/v0.15.0.zip) | 直接 / Direct | BSD-3-Clause | [LICENSE](licenses/go/LICENSE.txt) · [PATENTS](licenses/go/PATENTS.txt) |
| [golang.org/x/sys](https://pkg.go.dev/mod/golang.org/x/sys@v0.33.0) | [v0.33.0](https://proxy.golang.org/golang.org/x/sys/@v/v0.33.0.zip) | 间接 / Indirect | BSD-3-Clause | [LICENSE](licenses/go/LICENSE.txt) · [PATENTS](licenses/go/PATENTS.txt) |

## 其他声明依赖 / Other declared dependencies

下列模块由 go.mod 声明，未进入上述目标的主程序包依赖图。选择其他平台、构建标签或工具时，依赖范围可能不同。

These modules appear in go.mod and fall outside the application package graph for the targets above. Other platforms, build tags or tools may select different dependencies.

| 模块 / Module | 源码 / Source ZIP | 依赖 / Dependency | 许可 / License | 原文 / Notices |
|---|---|---|---|---|
| [golang.org/x/mod](https://pkg.go.dev/mod/golang.org/x/mod@v0.24.0) | [v0.24.0](https://proxy.golang.org/golang.org/x/mod/@v/v0.24.0.zip) | 间接 / Indirect | BSD-3-Clause | [LICENSE](licenses/go/LICENSE.txt) · [PATENTS](licenses/go/PATENTS.txt) |
| [golang.org/x/tools](https://pkg.go.dev/mod/golang.org/x/tools@v0.33.0) | [v0.33.0](https://proxy.golang.org/golang.org/x/tools/@v/v0.33.0.zip) | 间接 / Indirect | BSD-3-Clause | [LICENSE](licenses/go/LICENSE.txt) · [PATENTS](licenses/go/PATENTS.txt) |

## Go 与数据表 / Go and data tables

Go 运行时、标准库及所用的 golang.org/x 模块适用 [Go 许可](licenses/go/LICENSE.txt) 和 [专利授权](licenses/go/PATENTS.txt)。部分源码另有[文件级声明](licenses/go/NOTICES.txt)。各模块所用源码中的[补充版权信息](licenses/go/COPYRIGHTS.txt)与模块原文一并保留。Unicode 数据及生成表的相关授权见 [Unicode License v3](licenses/Unicode-3.0.txt) 和 [Unicode 使用条款](https://www.unicode.org/copyright.html)。特定数据版本另附的许可按其原文适用。

The Go runtime, standard library and listed golang.org/x modules include the [Go license](licenses/go/LICENSE.txt) and [patent grant](licenses/go/PATENTS.txt). See the [file-specific notices](licenses/go/NOTICES.txt) and [additional module copyrights](licenses/go/COPYRIGHTS.txt). For Unicode data and generated tables, see the [Unicode License v3](licenses/Unicode-3.0.txt) and [Unicode terms](https://www.unicode.org/copyright.html). Specific terms supplied with individual data releases continue to apply.

## YAML

go.yaml.in/yaml/v3 从 libyaml 移植的文件沿用 MIT 许可，其余文件采用 Apache-2.0。适用范围及原始署名见 [LICENSE](licenses/go-yaml-v3/LICENSE.txt) 和 [NOTICE](licenses/go-yaml-v3/NOTICE.txt)。本组件另附 [Apache License 2.0 全文](licenses/Apache-2.0.txt)。

The libyaml ports in go.yaml.in/yaml/v3 retain the MIT license. The remaining files use Apache-2.0. See the [file list and license notices](licenses/go-yaml-v3/LICENSE.txt), [NOTICE](licenses/go-yaml-v3/NOTICE.txt) and the [full Apache License 2.0](licenses/Apache-2.0.txt).
