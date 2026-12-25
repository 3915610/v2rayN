# tsubasa-engine

独立的无认证 SOCKS5 入口，不需要 TUN。默认只监听本机；不要将无认证入口暴露到不受信任的网络。

## 构建与启动

在模块目录执行（交叉构建命令使用 POSIX shell 语法）：

```sh
go mod tidy
go test ./...
go vet ./...
GOOS=windows GOARCH=amd64 go build -o tsubasa-engine.exe .
```

将产物放在 `bin/tsubasa/tsubasa-engine.exe`。父进程以 `tsubasa-engine.exe -config node.json` 启动，保持子进程 stdin 管道的写端打开，并持续读取 stderr 日志。

引擎先绑定 TCP 端口，再等待 relay 握手（最多 30 秒）。stdout 的 `TSUBASA_READY <实际监听地址>` 表示可以接入；启动失败输出 `TSUBASA_ERROR <单行原因>` 并非零退出。关闭 stdin 写端产生 EOF，或发送 SIGINT/SIGTERM，将触发正常退出（码 0）；Windows 推荐用 EOF。

## JSON 配置

| 字段 | 类型 | 说明 |
|---|---|---|
| name | string | 可空，仅用于日志 |
| servers | string[] | 必填、非空；`host:port`，IPv6 用 `[地址]:端口`；域名本地解析，优先 IPv4 |
| password | string | 必填，节点密码；限制配置文件访问权限 |
| fec | bool | 启用 FEC，默认 false |
| obfs | bool | 启用 relay 混淆，默认 false |
| paths | int | 1..16，越界或省略按 1 |
| portRange | string | 可空，或 `first-last`，1 ≤ first < last ≤ 65535 |
| portHopSeconds | int | 0 禁用，否则至少 5 秒 |
| socksListen | string | 默认 `127.0.0.1:0`，0 表示自动选端口 |
| tunAddr | string | IPv4 CIDR，默认 `10.9.0.2/24`；使用地址本身作为内层源 IP |

## 限制

- TCP CONNECT 需要服务器开启 streams；域名原样交给服务器解析。未协商 streams 不影响 UDP。
- 显式 IPv6 目标不支持：CONNECT 返回 `0x08`，UDP 丢弃。UDP 转发端点以 IPv4 返回，建议使用 IPv4 回环监听；具体非通配 IPv6 监听不能建立 UDP association。
- 不支持 BIND、SOCKS UDP 分片（FRAG 非零）或内层 IP 分片。UDP 域名目标在本地解析 IPv4，DNS 不走隧道。
- 每个 UDP association 锁定一个客户端端点、分配一个内层源端口；不同目标共用此端口，回包用其源地址和端口区分。控制 TCP 关闭或双向均无活动 5 分钟后释放。出站队列满时丢包，不阻塞 relay。
