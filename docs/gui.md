# LanLink Windows 桌面版

Windows 桌面版默认连接真实 Go core，界面需要 WebView2 运行时。从项目根目录启动。

```powershell
.\dist\LanLink-GUI.exe
```

默认信令为 `https://lanlink.example.com`。

如需使用本地 HTTP 代理，先启动代理，再到「网络」将「本地 HTTP 代理端口」填为代理的混合端口（Clash Verge Rev / Clash for Windows 常见 `7897`，FlClash / Mihomo 常见 `7890`）。点击「保存设置」，再点「测试已保存的设置」。端口保存在当前 Windows 用户设置中。清空端口并保存会恢复默认网络设置。代理处理 Worker 的 HTTPS 请求和信令 WebSocket，游戏数据通过 WebRTC 传输。

信令域名可在「网络」修改本次运行的设置，也可在启动前设定 `LANLINK_SIGNAL_URL`。`--mock` 可打开演示模式。真实和演示模式共用单实例，同一时间只打开一个。

发给朋友时附上 [三步使用说明](./friends.md)。

## 我如何手动验证

1. 在「工具 → 开始诊断」查看信令、STUN 和 TURN。只有两个 STUN 都返回 IPv4 映射时才显示映射判断。TURN 返回可用时，表示实际申请成功一个中继地址。信令不通时，TURN 显示尚未验证。
2. 房主创建房间，访客输入六位码加入。仪表盘应每秒刷新。连接后核对直连或中继标签、成员 RTT、探测丢包和质量标签。自动策略用于常规连接，切换为强制中继前先离开房间。
3. 房主在 Minecraft Java 中选择「对局域网开放」。访客到多人游戏页面查看重播的世界，或连接 `127.0.0.1:25565`。游戏流量应抬高上行或下行速率，停止流量后速率回落，60 秒前的峰值会移出窗口。
4. 测试手动隧道时，在房主机器启动一个只监听本机的游戏服务。双方在「游戏端口」添加相同协议和目标端口。访客选一个空闲的本机端口，然后在游戏里连接到该本机端口。访客停用后应无法建立该隧道的新连接。重新启用后可以连接，删除后该配置从列表消失。TCP 和 UDP 分别测试。
5. 在「记录 → 日志」导出 JSON，并确认能打开文件。关闭窗口应收进系统托盘，已有连接可继续使用。再次双击同一 EXE 应唤回同一个窗口。右键托盘图标选「退出 LanLink」应关闭房间和进程。
6. 退出正式版后用 `--mock` 启动，在「工具」循环演示六种状态。

## 指标含义

- 流量按 Pion 游戏 DataChannel 的实际消息字节计数，含隧道帧开销，单位为字节。速率按相邻采样差值计算，峰值保留最近 60 秒。
- 质量结合 WebSocket 心跳 RTT、成员对等探测超时率和 ICE 选中的直连或中继路径。房间有多个已连接成员时取较差的一条。探测丢包按最近最多 30 次对等探测统计。
- NAT 显示「映射一致」或「映射随目标变化」。两个 STUN 使用同一本机 UDP 端口，结果只描述这两次映射。手动诊断测量的是 TURN 中继地址分配耗时。在房间内复用已下发凭证，离线时通过一个短时诊断会话获取凭证，可能消耗一次建房额度。已有中继路径时，仪表盘也可据此标记 TURN 可用。
- 手动隧道只访问房主显式配置的本机协议和端口。手动隧道的访客监听限于回环地址，配置随房间结束清空。

## 构建与测试

准备 Go 1.24+、Node.js 22+、npm 和 `windres.exe`（MSYS2 UCRT64 的 binutils）。在项目根目录运行。

```powershell
.\app\gui\build.ps1 -Version 0.10.0
go test ./...
```

发布脚本将版本、图标和`requireAdministrator` 权限清单写进 EXE，可用 `-Icon <路径.ico>` 更换图标。脚本输出 SHA-256，使用 Go 链接器，无 UPX。

遇到 Defender 或 SmartScreen 提示时，先核对下载来源、发布方和 SHA-256，再查看 Windows 安全中心的检测名称。确认可信后，可将样本提交到 [Microsoft 文件提交](https://www.microsoft.com/en-us/wdsi/filesubmission)，注明版本、哈希和检测名。可分发代码签名版帮助核验发布者。保持系统防护开启。

浏览器开发模式使用 Mock。要运行 Go 的真实桌面绑定集成测试，先在 `worker` 运行 `npm run test:serve`，再从项目根目录运行。

```powershell
$env:LANLINK_E2E_SIGNAL = 'http://127.0.0.1:18787'
go test ./app/gui -run TestRoomsWithLocalWorker -count=1 -v
```

## 虚拟局域网

双方在仪表盘开启「虚拟局域网」后加入同一房间。成员虚拟 IP 可在仪表盘或「房间」复制。「网络」可切换局域网降噪，「工具」可查看实际网卡、地址、路由、网络类别和逐成员 Ping。双机验证见 [虚拟局域网验收](vlan.md)。

## 四小时挂机验收

在一个终端进入 `worker` 运行 `node test/serve.mjs`。如果 `curl.exe http://127.0.0.1:18787/health` 已返回 `ok: true`，可复用正在运行的测试 Worker。另开终端在项目根目录运行。

~~~powershell
$env:LANLINK_E2E_SIGNAL = 'http://127.0.0.1:18787'
$env:LANLINK_SOAK_DURATION = '4h'
New-Item -ItemType Directory -Path output -Force | Out-Null
go test -json ./core/statehub -run '^TestFourHourSoak$' -count=1 -timeout=4h10m | Tee-Object output/soak-rerun.jsonl
~~~

测试使用本地 Miniflare Worker、两个真实 Pion 对端和 TCP 回显服务。每秒采样房间状态，每 10 秒新开一条 TCP 连接并比对数据，每分钟记录 GC 后堆和 goroutine。以末尾的 `pass` 为准。公网 Cloudflare 中继另用两台机器的「强制中继」联机验证。
