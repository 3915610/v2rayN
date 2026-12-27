# v2rayN Tsubasa

## 相关仓库

| 用途 | 仓库 | 下载 / 使用 |
| --- | --- | --- |
| Android 客户端 | [3915610/nekobox-tsubasa](https://github.com/3915610/nekobox-tsubasa) | [下载 APK（Releases）](https://github.com/3915610/nekobox-tsubasa/releases) |
| Windows / macOS 客户端 | [3915610/v2rayN](https://github.com/3915610/v2rayN) | [下载 Windows x64 / macOS ZIP（Releases）](https://github.com/3915610/v2rayN/releases) |
| 服务端协议与一键部署 | [3915610/tsubasa](https://github.com/3915610/tsubasa) | 见下方一键部署命令 |

服务端一键部署（Linux，root 执行）：

```bash
curl -fsSL https://raw.githubusercontent.com/3915610/tsubasa/main/deploy/install.sh | sudo bash -s --
```

部署完成后把输出的 `tsubasa://import/v1/…` 导入链接粘贴到 Android、Windows 或 macOS 客户端即可。

本项目是支持 Tsubasa 节点的 Windows / macOS 客户端，基于 v2rayN 7.24.7。当前版本 **`v7.24.7-tsubasa.7`** 的内置引擎已升级至 **tsubasa 312.25**，与 **312.25 服务端**配套。Windows x64 上一版已通过真机验证，本次引擎升级后待复验；macOS arm64 为预览包，未做用户真机验收。

## 下载与运行

从 [Releases](https://github.com/3915610/v2rayN/releases) 下载 `v7.24.7-tsubasa.7` 对应平台 ZIP 包，解压到独立目录。包内已包含 xray、sing-box 等核心及 Tsubasa 引擎，无需另行下载。

| 平台 | 文件 |
| --- | --- |
| Windows x64（WPF） | `v2rayN-tsubasa-windows-64.zip` |
| macOS Apple Silicon（Avalonia，预览版） | `v2rayN-tsubasa-macos-arm64.zip` |
| macOS Intel | 暂未出包 |

macOS arm64 包解压后打开 `v2rayN.app`。Linux 交叉构建不运行 macOS 引擎；架构核对不代表 GUI、真实节点握手、系统代理或 TUN 已通过验收。

**macOS 首次打开：**此预览版未做开发者签名或公证。确认 ZIP 来自本仓库 Release 后，在 Finder 中右键 `v2rayN.app` →「打开」；若系统未提供该选项，在解压目录运行 `xattr -dr com.apple.quarantine ./v2rayN.app` 后重试。

**不要覆盖原版 v2rayN 目录。** 建议两版分目录使用，各自维护配置。迁移原版配置：关闭两版后把原版目录下的 `guiConfigs` 整个文件夹复制到本版目录覆盖即可（节点、订阅、分组、路由规则都在里面）；只拷 `guiConfigs`，不要拷 `bin` 和 exe。

## 添加与分享节点

- **粘贴导入：** 复制服务端一键脚本输出的 `tsubasa://import/v1/<base64url JSON>` 链接，在客户端粘贴导入。此格式与 NekoBox Tsubasa 客户端通用。
- **手动添加：** 在菜单中选择「添加 Tsubasa 服务器」，按服务端配置填写地址、端口、密码、FEC、obfs 和 paths。若启用端口跳跃，再设置 `Port Range` 和 `Port Hop Seconds`。
- **分享导出：** 可将 Tsubasa 节点导出为相同格式的链接。链接包含节点密码，请勿公开发布。

**obfs 由客户端单侧选择。** 312.25 服务端会自动应答客户端选择的形态，无需开启 `-obfs`。

### 端口跳跃

`Port Range` 格式为 `FIRST-LAST`，须满足 `1 <= FIRST < LAST <= 65535`；`Port Hop Seconds` 为 `0` 时关闭端口跳跃，启用时至少为 `5` 秒。端口跳跃与 `faketcp` 不兼容；本客户端固定使用 UDP 传输，不受此限制。

高丢包线路建议 `Port Hop Seconds` 设 **30**、paths **4**、FEC 开启；.6 起 packet FEC 定额按 generation 实际大小缩放，低速/QUIC 流量不再产生数倍冗余。

例如，将 `Port Range` 设为 `30000-50000`、`Port Hop Seconds` 设为 `30`，表示每 30 秒在该范围内切换端口。服务端也必须为整个端口段配置 `REDIRECT` 转发，或直接监听该端口段；仅填写客户端字段不足以启用端口跳跃。部署方式见 [Tsubasa 服务端仓库](https://github.com/3915610/tsubasa)。

## 流量转发与限制

启动 Tsubasa 节点时，客户端会启动随包分发的 `bin/tsubasa/tsubasa-engine`（Windows 为 `tsubasa-engine.exe`），由引擎在本机提供 SOCKS 入口。xray 或 sing-box 的出站流量转发到该入口，系统代理、TUN 和分流规则仍按原配置工作。

- **TCP：** 通过 Tsubasa streams 传输，服务端需使用 `-streams` 参数启动。
- **UDP：** 通过隧道转发数据包。
- **IPv6：** 不支持 IPv6 目标。
- **策略组与代理链：** 直接使用单个 Tsubasa 节点及节点测速正常；作为策略组或代理链的内嵌子节点时，Tsubasa 引擎不会自动启动。

## 构建

构建流程见 GitHub Actions 工作流 [`.github/workflows/build-tsubasa.yml`](.github/workflows/build-tsubasa.yml)。Tsubasa 引擎使用 Go 编写，源码位于 [`tsubasa-engine/`](tsubasa-engine/)。

许可证：客户端 [GPL-3.0](LICENSE)；内置 Tsubasa 引擎采用 PolyForm Noncommercial 1.0.0，商用需另获授权，全文与 Required Notice 见 [licenses/tsubasa/LICENSE](licenses/tsubasa/LICENSE) 与 [licenses/tsubasa/NOTICE](licenses/tsubasa/NOTICE)，发布包内 `licenses/tsubasa/` 亦含同样两份文件。