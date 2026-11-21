# 我如何手动验证

## 准备

按 [部署指南](deploy.md) 准备 Worker，并将新构建的同一个 `lanlink.exe` 发给两台 Windows 电脑。已运行 v1 信令的 Worker 可继续使用。请用普通用户终端运行。建议两台电脑分别使用家宽与手机热点，避免只验证同一路由器内的连接。日志应显示成员状态、“P2P 直连”或“Cloudflare TURN 中继”，以及双方 RTT。

## 阶段 2：先验证连通、RTT 和恢复

1. 无需启动游戏。房主运行 `lanlink.exe host --signal https://你的域名 -mc=false`，记下六位码。
2. 访客运行 `lanlink.exe join 123456 --signal https://你的域名 -mc=false`，用实际房间码替换 `123456`。
3. 两端应打印连接类型，并周期打印 `RTT`；第三人入房后每对成员都应连通并互相测 RTT。
4. 两端退出，均加 `--force-relay` 再建房/加入。两端必须显示“Cloudflare TURN 中继”并持续输出 RTT。未配置 Worker TURN secrets 时应有中文错误，不能以直连代替强制中继。
5. 在后面的游戏或持续 TCP echo 验证期间，只中断信令 WSS：例如本机可控 WebSocket 代理仅关闭 Upgrade 连接 10 秒后恢复，保持 UDP/TURN 与游戏流量可达。已有 P2P 的 RTT/数据应继续，信令恢复后成员 ID 不变，再加入第三人应正常。不要用暂停整个 Worker 证明独立性：全停 Worker 也会阻止新房间与凭证请求。
6. 信令保持可达时，短暂切换网络/关闭网络再恢复，等待 ICE 失败及自动重新协商日志，恢复后 RTT 应重新出现。重连期间游戏可能超时，游戏内重连后转发应再次可用；不要求已超时 TCP 无损续传。
7. 故意中断信令超过两分钟，确认已有可用 P2P 不被强行关闭，同时中文日志提示会话恢复失败。需要继续加入成员或恢复已坏链路时，重新建房。

标准 Go bool 参数使用 `--force-relay` 或 `--force-relay=true`，不要写成 `--force-relay true`。

## 阶段 3：隧道自动验收（先在本机运行）

在工程根目录使用 Go 1.24+；`-race` 另需 C 编译器。普通用户权限即可，测试不访问公网。

```powershell
go test ./core/service/portforward -v -count=1
go test -race ./... -count=1
go vet ./...
.\app\build.ps1
```

重点看 `TestTCP100MiBIntegrityAndHalfClose`（上下行各 104857600 字节、SHA-256、请求 FIN 后才响应）、`TestTCP50ConnectionsNoGoroutineLeak`（50 次连接后 session/槽位归零、goroutine 收敛）、`TestTCPHostHalfCloseStillReceives`、`TestTCPCloseUnblocksBackpressure`（慢流隔离与取消）、`TestTCPReadyCannotRaceOpenReturn` 和 `TestClosedChannelReleasesBusinessState`。`TestUDPOpeningDeadlineIgnoresKeepalive` 故意等待约 20 秒，确认未建连 UDP 不会被本机保活永久占额。MC 物理网卡测试默认跳过。

TCP 子协议升级为 `/v2/` 标签（增加 HELLO/credit），请重新构建并把同一新版 exe 发给所有朋友，不要混用旧版；Worker JSON 协议和配置无需因此改动。此处 TCP 子协议 v2 不代表已实现虚拟网卡 V2。

## TCP / Minecraft Java

1. 房主打开 MC Java 世界，点击“对局域网开放”，记下端口（例如 `51234`）。
2. 房主运行 `lanlink.exe host --signal https://你的域名 --target 127.0.0.1:51234`，记录显示的房间码。
3. 访客运行 `lanlink.exe join 六位码 --signal https://你的域名 --listen 127.0.0.1:25565 --mc=false`。
4. 等日志出现 connected，访客在 MC 多人游戏直接连接 `127.0.0.1:25565`。确认可以进入、移动、聊天、切区块。
5. 断开游戏再连接三次，确认每次新 TCP 通道可用。关闭房主游戏但保留 LanLink，再连接应失败且房主日志提示本机端口连接失败。
6. 第三位朋友用同一码加入，选本机空闲端口；确认每个人都显示与另外两人连通，两个访客可以同时进入房主世界。

## 阶段 4：Minecraft Java 自动发现

1. 房主在未开放局域网世界时运行 `lanlink.exe host --signal https://你的域名`。记下六位码，并确认终端提示“等待 Minecraft 局域网世界公告”。
2. 访客运行 `lanlink.exe join 六位码 --signal https://你的域名 --listen 0.0.0.0:25565`，打开 Minecraft Java 多人游戏列表。
3. 房主在单人世界点“对局域网开放”。核对 LanLink 日志里的本机 TCP 端口和游戏内显示的端口一致。访客等几秒，在局域网列表点击该世界进入。也可以手动连接 `127.0.0.1:25565`。
4. 房主退出世界。约 6 秒后应看到公告过期提示，访客随后停止重播。游戏列表可能短暂保留旧条目。房主重新开放后，确认访客能在同一房间加入新端口。
5. 多网卡默认对启用且支持 IPv4 组播的网卡收发。要单独复验某个网卡，先运行 `Get-NetAdapter` 查看名称，再加 `--interface "WLAN"`（换成实际网卡名）重试。更换网卡地址后重启对应 LanLink。
6. 若只做手动转发，房主显式写 `--target 127.0.0.1:实际游戏端口 --mc=false`，访客写 `--listen 127.0.0.1:25565 --mc=false`。如果自动发现失败但手动连接可用，检查 Windows 防火墙和网卡组播配置。

多开 Java 世界时，自动模式保持第一个仍持续公告的端口，直到公告过期。要指定某个世界，用 `--target` 固定端口，发现只转发与该端口相符的公告。Java 发现保留 MOTD 并改写 AD 端口。Bedrock 等游戏可按下面的 UDP 步骤手动连接。

## UDP

1. 启动本机 UDP 游戏或 echo 服务，房主运行 `lanlink.exe host --signal https://你的域名 --target 127.0.0.1:19132 --udp --mc=false`。
2. 访客运行 `lanlink.exe join 六位码 --signal https://你的域名 --listen 127.0.0.1:19132 --udp --mc=false`。
3. 访客手动连接 `127.0.0.1:19132`。如果游戏不支持 loopback，当前 V1 不保证兼容；先用 UDP echo 验证。
4. 用两个不同 UDP 源端口并行发送不同内容，返回数据必须分别回到原端口。空闲约 60–70 秒后再发包应能重新建通道。

UDP 保留数据报边界，最大 IPv4 UDP 载荷 65507 字节；无序且零重传，拥塞时允许丢包。

## 强制 Cloudflare TURN

1. 两端退出并重新创建房间，**两端均加 `--force-relay`**（旧 `-relay-only` 仍兼容）。
2. 重复 TCP 和 UDP 验证。日志必须显示“Cloudflare TURN 中继”，不能只以 connected 判断。
3. 再去掉该参数重试正常模式，ICE 可在直连不可用时选择 relay。
4. 使用真实 Cloudflare 凭证持续游戏超过一小时，检查刷新配置及恢复后的 RTT/数据，特别记录中继 allocation 到期行为；本机 ICE restart 测试不能代替这项公网长局验证。信令房间是无人两小时清理，不会因在线两小时而关闭。测试 fixture 的虚拟凭证不能用于真实 Cloudflare 中继。

## 边界与清理

1. 输入错误房间码、非数字码、占用端口、错误域名，确认有中文上下文提示。
2. 访客 Ctrl+C，其他成员应看到 leave；房主仍可服务其他访客。
3. 房主 Ctrl+C，当前 Go 访客应提示房主离开并退出，本机监听释放；离开的成员凭证不能继续调用 `/turn-credentials`。房间元数据在最后一人离开两小时后清理。
4. 使用非本机电脑尝试直接连接访客的监听 IP：应被拒绝。MC 模式允许本机网卡地址作为来源，其他来源不可用。
5. 按上面的信令独立性及 ICE 自动恢复步骤验证。现有游戏 TCP 会话不会保证透明续传；恢复后可在游戏中重新连接，超过会话宽限则重新建房。

## 开发者自动验证

```powershell
go test ./...
go vet ./...
cd worker
npm ci
npm run typecheck
npm test
npm run test:integration
npx wrangler deploy --dry-run
```

自动测试覆盖本机真实 Pion、多人信令、双向各 100 MiB SHA-256 与双向半关闭、连续 50 次连接资源收敛、慢流隔离和取消、UDP 来源隔离/边界/打开期限、业务 session 可回收、MC 端口改写，以及 Miniflare 中真实 SQLite DO/WebSocket。跨公网 NAT、真实 TURN 和实际 Minecraft 客户端仍需上面的双机验证。

真实 exe 与测试 Worker 联调（一个终端启动 `cd worker; npm run test:serve`，另一个终端在项目根运行）：

```powershell
.\app\build.ps1
$env:LANLINK_E2E_SIGNAL = 'http://127.0.0.1:18787'
go test ./app/cli ./core/transport -run 'TestExecutableWithWorker|TestRecoveryWithWorker' -v -count=1
Remove-Item Env:LANLINK_E2E_SIGNAL
```

本机实际网卡的 MC 全链测试可另外设置 `LANLINK_MULTICAST_INTERFACE`，步骤见 `core/service/portforward/README.md`。安装兼容 C 编译器的开发环境可以使用 `go test -race ./...` 检查并发；发布 exe 仍通过关闭 CGO 的构建脚本生成。
