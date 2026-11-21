# 阶段 2 验收记录

日期：2026-11-16。环境：Windows amd64、便携 Go 1.27.3、Node.js 24；发布构建关闭 CGO，未部署公网。

本次通过：

- `go test -race ./... -count=1`、`go vet ./...`、`go mod tidy -diff`。
- 真实 Pion 三人全连接、双方控制通道 ping/RTT、信令同时断开时原业务 DataChannel 继续发送、原身份恢复、ICE restart 后原通道继续发送。
- 首次 offer 丢失后自动恢复并重新协商；满员恢复快照接纳替换成员；超时成员保留可用 P2P 并释放信令名额；401 永久拒绝停止恢复且 P2P 继续传输。
- 真实本机 TURN 服务的 allocation、双侧 relay 候选、双方 RTT 和业务数据传输。使用仓库原有 Pion TURN 依赖；这不是 Cloudflare 公网中继验证。
- Worker TypeScript 检查、2 项单元测试、4 项真实 Miniflare/workerd SQLite DO/WebSocket 集成测试及 Wrangler dry-run 打包。覆盖原身份恢复、两端恢复顺序、对象重建、旧 socket 替换、非法/跨房凭证、离线名额上限、过期释放及原有信令边界。
- 两个独立发布版 exe 连接本机 Worker：新 `join 六位码` 语法、双方直连和 RTT 日志、2 MiB+ TCP 往返/半关闭、UDP echo。
- Go transport 连接本机真实 Worker 后同时关闭双方信令 socket，恢复原成员 ID，并用原 DataChannel 继续发送。
- Windows 单 exe 编译、中文帮助与参数校验。

exe 联调首次复验遇到 Windows UDP 端口拒绝绑定：测试原先只探测 TCP 空闲端口，现改为 TCP/UDP 均可绑定才选用，并在进程启动报错时立即失败；修正后两套 Worker 联调均通过。

未验证：自定义域名部署、跨公网 NAT、真实 Cloudflare TURN 流量/费用、一小时以上中继长局、Windows 控制台真实 Ctrl+C 事件、实际 Minecraft 客户端，以及本轮物理网卡 MC 组播。测试 Worker 的 TURN 上游为 mock；本机 TURN 测试不能证明 Cloudflare 账户或公网网络可用。

GUI 与虚拟网卡未实现。信令身份恢复宽限两分钟，过期后保留仍可用的 P2P，但新成员管理或已坏链路恢复需要重新建房。已中断的游戏 TCP 不保证透明续传。

阶段 2 历史发布文件大小 12,106,752 字节，SHA-256：`3C17AFEEAA02596002F76A91F52968EB5AE4DC031A51F7E010BD62150B2CE19F`；已被下述阶段 3 发布版替代。复验命令和双机步骤见 [我如何手动验证](manual-test.md)。

# 阶段 3 验收记录

日期：2026-11-16。环境：Windows amd64、已有便携 Go 1.27.3、GCC（竞态检测）、Node.js 24.13.1。Go 模块最低版本仍为 1.24，依赖未新增。未部署公网，未装驱动或虚拟网卡。

## 已通过

- `go test -race ./... -count=1 -timeout=8m`：CLI、portforward、transport 全部通过；portforward 41.805 秒。
- `go vet ./...`、`go mod tidy -diff`：无错误、无依赖变更。
- 对关键隧道测试额外执行三轮 `-race -count=3`：每轮上下行各 104857600 字节，SHA-256 一致，Guest FIN 后 Host 才响应，耗时约 21–23 秒/轮（竞态检测开启）。
- 每轮连续 50 次连接：session 和 TCP slot 归零；稳定轮 goroutine 60 → 60，业务 goroutine 4 → 4（其他轮因上轮 transport 异步清理出现总数下降）。该断言是有界等待收敛及业务栈检查，不是承诺进程总数在每一时刻完全相等。
- Host 先半关闭后继续接收 Guest 数据；Host/Guest 均正常完成 EOF/ACK 和清理。
- 慢目标不读取时，同一个 PeerConnection 上的另一健康 TCP 流正常收发；关闭 Service 解除背压中的本机写入。
- 故意延迟本地 Open 返回，使远端 OnOpen 先执行：HELLO/READY 握手正常，不丢早到 READY；服务端先发数据正常交付。
- 保持 PeerConnection 存活，关闭通道后两个业务 session 的弱引用均可被 GC；不以删除 sessions map 代替业务引用释放验证。
- UDP 在没有 SDP/ICE、通道始终 Connecting 时，即使每 25ms 发送本机保活，仍在约 20 秒释放该通道；原 UDP 来源隔离和最大报文测试通过。
- 新旧 CLI 参数单测：`--target IPv4:端口`、`--listen IPv4:端口`、两端 `--udp`、旧独立 UDP 端口、地址边界与冲突提示。
- 修复构建脚本 UTF-8 BOM 后，在 Windows PowerShell 5.1 实际执行 `app/build.ps1`，发布 exe 中文帮助正常；非回环目标被中文提示拒绝、退出码为 1（预期）。
- 两个独立发布 exe 连接本机真实 Miniflare/SQLite DO Worker：新 target/listen 地址语法、双方直连/RTT、2 MiB+ TCP 往返及半关闭、UDP echo；`TestExecutableWithWorker` 通过。
- `TestRecoveryWithWorker`：本机 Worker 信令恢复和原业务通道继续传输通过。

回归中曾发现关闭时重新注册 Pion OnClose 引发 `sync: unlock of unlocked mutex`：该版本 setter 会重置执行中的 sync.Once。现已改成只安装一次 Pion 处理器、关闭时清空间接业务回调，修复后全工程竞态检测及三轮压力回归均通过。

## 发布文件

`dist/lanlink.exe`：12,128,768 字节，CGO 关闭，SHA-256：

```text
6925DE252C223F7E98A43868BAC4A583E21D5BC636954533BE4CDBC87F82FCD9
```

TCP 业务标签已升级为 `lanlink/pf/tcp/v2/`，双方需使用同一新版 exe；Worker JSON 信令仍为 v1，不需修改 Worker。这里的 TCP v2 不是虚拟网卡 V2。

## 未验证与边界

本轮未运行物理网卡 MC 组播测试（环境变量未指定，测试显式跳过），未运行实际 Minecraft 客户端、自定义域名部署、跨公网 NAT、真实 Cloudflare TURN 或一小时以上中继长局、真实控制台 Ctrl+C 事件。测试 Worker 的 TURN 凭证是不可用于公网的虚拟凭证；本机 Pion TURN 测试不等价于 Cloudflare 中继验收。

Pion 在 PeerConnection 生命周期内仍可能保留已关闭 DataChannel 的元数据；本轮保证关闭后清除业务队列/socket/Service 回调引用，未声称无限次连接下第三方通道元数据完全不增长。GUI、驱动与虚拟网卡均未实现。

## 2026-11-18 Windows 复验

- `LANLINK_MULTICAST_INTERFACE=WLAN` 下，`go test -race ./... -count=1 -timeout=8m -v`、`go vet ./...`、`go mod tidy -diff` 通过。使用 Windows amd64、Go 1.27.3；未改变模块依赖。
- 100 MiB 测试改用两种确定性、不重复固定块的字节流。真实 Pion 隧道上下行各 104857600 字节，SHA-256 均一致，Guest FIN 后 Host 才回包；传输约 24 秒（开启竞态检测）。连续 50 次连接后，两端 session 和 TCP 槽位均归零，总 goroutine 64 → 64，业务 goroutine 4 → 4。Host 先半关闭、慢流隔离、UDP 数据报边界/来源隔离/打开超时也通过。
- `TestMinecraftMulticastRelay` 在本机物理 WLAN 通过：收到保留 MOTD、改写为访客监听端口的公告，按公告源 IP 和新端口完成 TCP ping/pong。这不是实际 Minecraft 客户端验收。
- 单独输出的 CGO 关闭 Windows exe 与现有 `dist/lanlink.exe` 逐字节相同，无需替换。实际执行中文帮助；`TestExecutableWithWorker` 和 `TestRecoveryWithWorker` 使用本机 Miniflare/SQLite DO 均通过，涵盖两个 exe 的六位码、直连 RTT、TCP 半关闭与 UDP echo，以及 Go transport 的信令恢复。

未部署公网，未验证真实 Cloudflare TURN、跨公网 NAT、真实 Minecraft 双机联机或控制台 Ctrl+C。



## 阶段 4 验收 · 2026-11-19

Windows amd64，Go 1.27.3，物理 `WLAN`。同时启用 `LANLINK_MULTICAST_INTERFACE=WLAN` 和 `LANLINK_E2E_SIGNAL=http://127.0.0.1:18787` 后，`go test -race ./... -count=1 -timeout=5m -v` 通过。`go vet ./...` 和 `go mod tidy -diff` 也通过。

- TCP 发收各 104857600 字节，SHA-256 相符，FIN/EOF 正常。连续 50 次连接后 session 和 TCP 槽位归零，总 goroutine 60 → 60，业务 goroutine 4 → 4。UDP、慢流隔离和取消测试通过。
- WLAN 集成测试用本机模拟游戏服务器验证自动选端口、经 DataChannel 转发、按约 1.52 秒间隔重播、从公告源地址连接、原始公告停止后目标过期，以及同机重播不会被房主重新采用。
- 两个发布版 exe 连接本地 Miniflare/SQLite DO，使用六位码加入同一房间。模拟局域网世界关闭并用新端口重开，访客从发现公告连接，切换前后都完成 TCP ping/pong。独立的固定目标 TCP/UDP 和 Worker 信令恢复联调也通过。
- 核对 Minecraft Java 1.21.1 的公告解析字节码。端口值截在 `[/AD]`，其后的本机防回环标记不参与解析。

发布文件 `dist/lanlink.exe` 为 Windows amd64 单文件构建，CGO 关闭，大小 12148224 字节，SHA-256 为 `A3AFA4C6BD47A64221B001449F7782B9F8EC8468EAF15E004A40DD126C13A492`。此构建通过 `--signal` 或 `LANLINK_SIGNAL_URL` 接收域名。

公网自定义域名、真实 Cloudflare TURN、实际 Minecraft 双机客户端及每张物理网卡仍待验收。手动步骤见 [验收指南](manual-test.md)。

## 阶段 6／7 验收 · 2026-11-20

- Windows 发布版为 0.7.0。GUI 与 CLI 默认连接编译时注入的自建信令域名（仓库内以 `https://lanlink.example.com` 占位）。正式 Worker 已部署在该自定义域名上。本机直连 HTTPS 被重置，借助本机现有代理可访问 `/health` 和 `/whoami`，创建房间、接通信令 WebSocket 和获取短期 TURN 凭证。
- 同一台 Windows 上启动两个发布版 CLI，均选择 `relay ↔ relay`。通过正式 Cloudflare TURN 验证 TCP 双向半关闭与完整回显。4 KiB、16 KiB、128 KiB 分别用时约 1.1、4.6、24.2 秒。假游戏服务在收到 EOF 后一次性回显，耗时包含握手、发送、半关闭和返回。游戏数据的延迟和吞吐请在两台实际联机电脑上再测。
- 公网交互式 TCP 复测在同一连接上连续完成 5 次 256 字节请求和回显，单次 0.38–1.24 秒。首次建链遇到信令心跳超时和 ICE 建连失败，重试后通过。
- `go test -race ./... -count=1 -timeout=5m`、`go vet ./...`、`go mod tidy -diff`、SCTP 补丁回归、Worker 测试与 dry-run、Playwright 测试通过。覆盖 100 MiB TCP 完整性、连续 50 条连接、三人全连接、本地 TURN、GUI 六态、主题与尺寸、诊断及导出。
- 本机挂机在 23 分钟时按要求结束。已完成 139 次 TCP 完整回显，最后一次采样的 GC 后堆为 2,925,096 字节，goroutine 为 79。`output/soak-patched.jsonl` 末尾的 `fail` 由手动终止产生。完整四小时复跑见 [挂机验收](gui.md#四小时挂机验收)。
- 原生 Wails 正式版启动成功，仪表盘显示实时模式和正式信令域名。第二次启动复用了同一个窗口和进程。Windows 锁屏期间无法点验窗口唤回、托盘菜单和原生保存对话框。步骤见 [GUI 验收](gui.md)。

`dist/LanLink-GUI.exe` SHA-256 `9B8CAA2696455E3DF6A3149A87193E935C278DDE646C1FBFC129C629B1C48C4C`。

## 0.7.1 本地 HTTP 代理

- 通过 Go 测试验证 HTTPS 和 WebSocket 均使用 HTTP CONNECT，端口设置可以保存、重启恢复和清空。
- 清除测试进程的代理环境变量后，两个发布版 CLI 使用 `--proxy-port 7897` 连正式 Worker，完成房间信令、Cloudflare TURN 中继和同一 TCP 连接的 5 次完整回显。

- GUI 使用的 StateHub 设置 `7897` 后，正式信令、STUN 和 TURN 诊断均通过，并成功创建房间。Windows Go 全量竞态回归、vet、模块校验及两套 Playwright 测试通过。

`dist/LanLink-GUI.exe` SHA-256 `6A0CC01568E342E46C431C86FFA998AE25F46AC8AD7D01B85130A31A0BC6575E`。

## 0.8.0 多人成网与虚拟局域网 · 2026-11-20

- Windows Go 竞态回归、`go vet ./...`、`go mod tidy -diff` 通过。覆盖原 TCP/UDP 转发、Minecraft 多播、三人全连接、信令恢复、本地 TURN，以及新版 Worker 配合内存网卡完成三人单播、全房间换段、源地址校验和退房清理。GUI 真实端口联调用例因本机 `25565` 已被占用而跳过。
- Worker 类型检查、单元测试、集成测试和发布 dry-run 通过。正式域名的 Worker 版本为 `957a2675-69da-468e-bba5-63da9701c4fa`。通过 `7897` 创建房间和加入均成功，并实测房间由 `10.26.0.0/24` 同步换到 `10.26.1.0/24`。
- 正式 Worker 数据面用同机三个成员及内存网卡复测。VLAN 的 ICE 枚举排除了 `LanLink` 接口，STUN/TURN 按系统路由出站。最终代码下默认策略和仅中继均完成三个成员对的 IPv4 转发，分别耗时约 38 秒和 49 秒。另一次仅中继在 60 秒内完成两对后超时，公网建连稳定性仍待双机验证。
- GUI 与 CLI 的 Windows amd64 构建通过，校验了 `requireAdministrator` 清单和内置 Wintun DLL 的加载。非管理员进程已实测收到中文权限提示。真实网卡创建、系统路由清理和两台电脑互 ping、iperf3 等管理员双机验收待运行。命令见 [虚拟局域网验收](vlan.md)。

| 文件 | SHA-256 |
| --- | --- |
| `dist/LanLink-GUI.exe` | `452287A80C63CF60ED63CA51B5A5A8815EDB71F3360B80E4706929B58A306424` |
| `dist/lanlink.exe` | `339223916EC2301AFE09BC58F0BC62EE356EDCEA54089203D8DF7AF0B680DDB4` |

## 0.10.0 虚拟局域网群发与模式切换 · 2026-11-20

- Windows `go test -race ./...`、`go vet ./...`、`go mod tidy -diff` 通过。新版 Worker 和三个 Pion 对端配合内存网卡，验证了定向广播、有限广播、Minecraft 组播、逐成员原样接收、降噪开关、防环和原有单播。Windows ICMP API 通过本机回环测试。防火墙作用域与组播路由的安装、所有权及撤销通过单元测试。
- Worker 单元、集成测试和类型检查通过。前端生产构建、Playwright mock 和模拟 Wails 桥接测试通过。测试覆盖模式切换、权限提示、IP 复制、降噪、虚拟网卡诊断、主题和窗口尺寸。 响应式回归确认 980、999、1000、1180px 窗口在两种主题下均并排显示「公告转发」和「虚拟局域网」，卡片无横向溢出。
- 当前运行环境未提权，真实 Wintun 配置和清理用例跳过。GUI 端口转发联调用例因本机游戏占用 `25565` 跳过。双机 Minecraft 发现与真实网卡验收见 [虚拟局域网验收](vlan.md)。

| 文件 | SHA-256 |
| --- | --- |
| `dist/LanLink-GUI.exe` | `F5903EC92CA890B7CC88253628F8A45FD591DC9D04BBF52856F9DF8913B264E1` |
| `dist/lanlink.exe` | `E978B9C3E881F63FE0E6E72AF5E409F8A6BA42512F848E42625258F95CBA8BB9` |


## 0.10.1 Windows 虚拟网卡配置修复

- Windows IPv4 接口属性写入前将 SitePrefixLength 清零。本机只读探测确认系统读取接口属性时可能返回非零值，新增回归覆盖读取到 64 的情况。
- 全量 Go 竞态回归、go vet、GUI 和 CLI Windows amd64 构建通过。驱动网卡的创建、换段和清理仍需管理员环境复验。

| 文件 | SHA-256 |
| --- | --- |
| dist/LanLink-GUI.exe | D3806C8977A28C765F5BD7ADF249CE3A1B14A0DFB32F69CE337D416A781AC0C4 |
| dist/lanlink.exe | 50DB76EC5EFED9F3A599E6ABAC1DF03E3DC3DF65D917ACD6BB95DE8F936168B5 |
