# LanLink

Windows 单 EXE 的 P2P 游戏联机工具，支持端口转发和 Wintun 虚拟局域网。Go + Pion WebRTC 将游戏数据通过 DataChannel 转发，信令使用 Cloudflare Worker、SQLite Durable Object 和 WebSocket。0.10.3 启动时请求管理员权限。双方开启「虚拟局域网」并选择「仅直连」即可使用 P2P 模式。需要代理的一端可照常填写本地信令代理端口。

Windows GUI 默认连接真实 core，支持实时指标、诊断和手动隧道，参见 [GUI 构建与手动验证](docs/gui.md)。命令行支持 Minecraft Java 局域网自动发现。房主可从本机公告自动选择游戏端口，访客在本机重播；TCP 半关闭、发送水位与每流 credit 背压、UDP 零重传继续可用。集成测试覆盖双向各 100 MiB 完整性、连续 50 次连接的 goroutine 收敛、慢流隔离和取消。保留阶段 2 的多人全连接、双向 ping/RTT、ICE 与信令恢复、`--force-relay`。虚拟局域网模式支持 IPv4 单播、广播和组播，可在仪表盘切换。

## 快速开始

1. 按 [部署指南](docs/deploy.md) 部署自己的 Worker、自定义域名和 Cloudflare TURN。
2. 安装 Go **1.24+**（当前锁定的 Pion 版本要求 1.24），在项目根目录执行：

```powershell
go test ./...
.\app\build.ps1 -SignalURL https://lanlink.example.com
```

将 `dist/lanlink.exe` 分给朋友。域名可编译进 exe，密钥只能放在 Worker secrets 中。

3. 房主运行下列命令，再在 Minecraft Java 单人世界点击“对局域网开放”。LanLink 会打印房间码和自动识别出的游戏端口。

```powershell
.\dist\lanlink.exe host
```

4. 访客用房主显示的六位房间码加入，打开 MC Java 多人游戏列表并进入房主的局域网世界。

```powershell
.\dist\lanlink.exe join 123456 --listen 0.0.0.0:25565
```

此监听仍只接受本机来源。也可以在游戏里手动连接 `127.0.0.1:25565`。固定端口的服务器可在房主端显式指定 `--target 127.0.0.1:25565`，访客用 `--listen 127.0.0.1:25565` 手动连接。客户端默认使用 `https://lanlink.example.com`。本机需要 HTTP 代理才能连信令时，GUI 在「网络」填写本地代理端口，CLI 两端按需加 `--proxy-port 7897`。要使用其他域名，两端可加 `--signal https://lanlink.example.com`。

UDP 游戏：两端加 `--udp`，默认使用 `--target` / `--listen` 的端口；房主自动选择 MC TCP 目标时，UDP 端口默认保持 25565，也可用 `--udp 19132` 单独指定。TCP 转发仍同时启用。MC Java 公告以外的广播发现不在 V1 范围内，请手动连接。非 MC 游戏可加 `--mc=false`。

```powershell
lanlink.exe host --signal https://lanlink.example.com --target 127.0.0.1:19132 --udp --mc=false
lanlink.exe join 123456 --signal https://lanlink.example.com --listen 127.0.0.1:19132 --udp --mc=false
```

仅验收阶段 2 连通性时，两端加 `-mc=false` 即可，无需启动游戏；连通后自动打印直连/中继和双方 RTT。两端均加 `--force-relay` 检查 TURN。原 `-room`、`-relay-only` 参数继续兼容。

信令暂时断开会保留已有 P2P，自动用内存中的临时令牌恢复；Worker 为掉线成员保留两分钟身份。ICE 失败后自动重新协商。网络故障期间已中断的游戏 TCP 不保证透明恢复，必要时在游戏内重新连接。长于一小时的真实 Cloudflare 中继会话仍需单独验收。

## 验收与设计

- [异网直连实测与排查](docs/cross-network.md)：本机 NAT 实测数据、自动端口映射、端口预测、
  `lanlink nat` 用法，以及「为什么以前能直连、现在只能中继」。

- [发给朋友的三步说明](docs/friends.md)。

- [我如何手动验证](docs/manual-test.md)：双机、多人、强制 TURN、TCP/UDP、MC 发现、退出清理。
- [部署](docs/deploy.md)：自定义域名、SQLite 迁移、secrets、构建。
- [双机虚拟局域网验收](docs/vlan.md)：启动、ping、iperf3 和退出清理。
- [架构与协议](docs/architecture.md)：V1/V2 边界、信令、ICE、DataChannel。
- [安全和已知限制](docs/security.md)：六位码、凭证有效期、本机监听、隐私与故障恢复。

命令行报错包含中文上下文。按 Ctrl+C 关闭；房主离开后访客 CLI 结束本局，信令房间在最后一人离开两小时后清理，最多八人。当前协议 v1 使用 `/ws`、`/turn-credentials`、`/whoami`，TURN 凭证一小时；完整配置与 curl/wscat 测试见 [Worker 新手指南](worker/README.md)。


