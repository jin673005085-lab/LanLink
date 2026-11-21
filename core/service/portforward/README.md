# V1 端口转发（阶段 3）

`Start(ctx, Network, Config)` 只依赖 transport 提供的房间、成员和 DataChannel；由 transport 的 `OnChannel` **同步**调用 `Service.Handle`，必须先安装接收器再让 Pion 开始入站读取，不能无屏障地 `go Handle(...)`。`Network.Open` 只创建通道，不保证已打开；业务层负责打开期限。取消上下文或 `Close()` 会关闭监听、TCP/UDP socket 和业务通道。

## 地址与兼容

```powershell
lanlink.exe host --signal https://你的域名 --target 127.0.0.1:25565 --mc=false
lanlink.exe join 123456 --signal https://你的域名 --listen 127.0.0.1:25565 --mc=false
```

- `Config.Target` / `--target` 只允许数字 IPv4 回环地址（127.x.x.x），不解析 DNS；不是任意目的地代理。CLI 开启 MC 发现并省略 `--target` 和 `--tcp` 时启用 `Config.AutoTarget`。关闭发现时默认 `127.0.0.1:25565`。旧 `--tcp 端口` 继续兼容，两个参数互斥。
- `Config.Listen` / `--listen` 接受回环 IPv4:端口；显式使用 `0.0.0.0:端口` 可支持 MC 发现地址。无论监听范围如何，TCP 仅允许本机来源。UDP 只绑定回环地址；TCP 通配监听时 UDP 仍绑定 `127.0.0.1`。
- 旧 `Config.TCPPort/ListenPort` 和 `--listen 25565` 保留。旧版仅填端口、开启 MC 发现时自动使用 TCP 通配监听；显式填 `127.0.0.1:25565` 不会自动扩大范围。
- 两端 `--udp` 启用 UDP，使用各自上述端口；房主也兼容 `--udp 19132` 指定独立 UDP 目标端口。UDP 是额外启用，不会禁用 TCP。

## 手动隧道与多实例路由

`Config.Protocol` 设为 `"tcp"` 或 `"udp"`，`Config.TargetPort` 设为房主预先配置的目标端口；两端使用相同的协议和目标端口。访客用 `Listen` 或 `ListenPort` 指定本地监听地址；UDP 单协议不会创建 TCP 监听器。房主可用 `Target` 指定相同端口的 IPv4 回环地址，不填则使用 `127.0.0.1`。`Target` 与 `TargetPort` 不一致时启动失败。

手动隧道不能启用 `Discovery` 或 `AutoTarget`。Minecraft 发现和兼容 CLI 标签应交给另一个 `Protocol` 留空的默认实例。`Protocol` 留空保持原来的 TCP 和可选 UDP 行为。

```go
hostTCP, err := portforward.Start(ctx, room, portforward.Config{
    Role: "host", Protocol: "tcp", TargetPort: 25565,
})
// 访客：Config{Role: "guest", Protocol: "tcp", TargetPort: 25565, ListenPort: 25566}
// UDP：两端 Protocol 改为 "udp"；房主和访客分别配置目标端口和监听端口。
```

`OnChannel` 回调中依次对服务调用 `Matches(peer, dc)`，只将通道同步交给第一个匹配的实例 `Handle(peer, dc)`；全部未匹配时关闭通道。调用方应阻止配置重复的手动协议和目标端口。手动标签格式为 `lanlink/pf/manual/v1/<tcp|udp>/<目标端口>/<32位随机hex>`，只匹配房主本机显式配置的协议及端口，并校验成员角色和 DataChannel 的可靠性；标签中的端口从不被当作任意目的地址拨号。

## 通道协议

### TCP

`lanlink/pf/tcp/v2/<32位随机hex>`：每条 TCP 连接一条 ordered/reliable DataChannel。二进制首字节：

| 类型 | 值 | 载荷 |
| --- | --- | --- |
| DATA | 0 | 1–16384 字节 TCP 数据 |
| FIN | 1 | 无 |
| FIN_ACK | 2 | 无 |
| READY | 3 | 无 |
| HELLO | 4 | 无 |
| CREDIT | 5 | 无，返还一帧 DATA 额度 |

流程：Guest 安装接收回调 → 通道打开后发送 HELLO → Host 收到 HELLO 后拨号本机游戏 → 成功后发 READY → 开始双向传输。这样即便 `Open` 返回前远端通道已打开，也不会丢失 READY。每次等待握手最多 15 秒，Host 拨号最多 10 秒，未打开通道最多 20 秒；游戏发来的首包也会在 READY 后有序交付。

FIN 排在之前的数据之后，接收端先写完 TCP 数据，再执行 `CloseWrite` 并回复 ACK；双方 FIN 且本方 FIN 被 ACK 后释放通道。支持 Guest 先半关闭后等待响应，也支持 Host 先半关闭而继续接收 Guest 数据。网络中断不承诺透明续传。

双层背压：

1. DataChannel 发送高水位 512 KiB、低水位 256 KiB，使用 `BufferedAmountLowThreshold` 唤醒，发送水位等待上限 30 秒。
2. 每方向固定 32 帧 DATA credit，最大 512 KiB 在途业务数据。接收端写入本机 TCP 后才返还 credit；credit 直接由消息回调处理，不排在慢 TCP 写入之后。`OnMessage` 不等待本机 TCP，也不阻塞等待队列空间，避免耗尽 SCTP 关联的共享接收窗口、拖住其他健康连接。协议超额立即关闭该流；TCP 写入或 credit 等待超过 30 秒关闭该流。

TCP 标签已从早期无版本标签升级为 `/v2/`，以免与缺少 HELLO/credit 的旧 exe 混用。双方需使用同一新版 exe；Worker JSON 信令协议仍为 v1，虚拟网卡 V2 与此 TCP 子协议版本无关。

### UDP

`lanlink/pf/udp/<32位随机hex>`：每个访客 UDP 来源 socket 一条通道，`ordered=false,maxRetransmits=0`。一条二进制消息就是一整个 UDP 数据报，支持 0–65507 字节，不分片为多个业务消息。Host 每条通道独占一个 UDP socket，返回数据不会串到其他来源。

每来源待发队列最多 8 个报文，SCTP 已排队超过 256 KiB 就丢弃新数据。零重传不保证到达或顺序。双向无数据 60 秒释放通道，每 10 秒检查；未打开通道 20 秒释放，持续的本机保活不能续期打开期限。

### 资源与退出

每成员最多 64 条业务通道，服务总共最多 256 条（含 MC/UDP）。TCP 本机 accept 也有 64 个并发槽位。Pion 可能在 PeerConnection 生命周期内保留关闭的 DataChannel；本层通过可清除的回调状态间接引用业务对象，关闭时解除队列、socket 和 Service 的业务回调引用，不在关闭时重设 Pion 的 OnOpen/OnClose（这些 setter 会重置内部 sync.Once）。Pion 自身保留的通道元数据最终在 PeerConnection 关闭时释放；不承诺长期无限开关通道时总内存完全不增长。

## Minecraft 发现和本机边界

`lanlink/pf/mc/v1`：Host 到 Guest 的可靠有序单向公告通道。消息为原始 MC Java `[MOTD]...[/MOTD][AD]端口[/AD]` 字节，最大 2048 字节。Host 仅接受本机 IPv4 来源。显式目标只转发匹配端口的公告。自动模式选择首个有效世界的 `127.0.0.1:端口`，6 秒无刷新则释放目标并提示。Guest 改写为监听端口，每 1.5 秒重播，收不到新公告 6 秒后停止。

Host 在可用 IPv4 组播网卡上加入 `224.0.2.60:4445`。Guest 在每张可用 IPv4 组播网卡上发送，可用 `--interface` 限定为单一网卡。Guest 发送启用组播回环和 TTL=0，并在 `[/AD]` 后附上本机重播标记，避免同一台电脑上的 LanLink 房主进程再次转发这条公告。

Minecraft 按公告的**来源 IP**连接，往往是本机物理网卡地址。因此要用发现列表进入游戏时，Guest 请显式使用 `--listen 0.0.0.0:25565`，或保留旧的仅端口写法。accept 后立即拒绝非回环、非启动时本机 IPv4 的来源，禁止其他局域网主机借用隧道。网卡地址变化后应重启 Guest。显式回环监听时，优先手动连接 `127.0.0.1:端口`。

多 VPN/多网卡环境请指定实际游戏网卡。不会修改 Windows 防火墙；Java 能否收到组播仍需实际版本和网络验收。V1 只做 MC Java 公告，不包含基岩版发现。

## 验证

```powershell
go test ./core/service/portforward -v -count=1
go test -race ./... -count=1
```

真实本机 Pion + 假游戏服务端/客户端覆盖：

- 上下行各 **100 MiB（104857600 字节）**流式 SHA-256 校验，Guest 半关闭后 Host 才响应，不将全部测试数据存入内存。
- Host 先半关闭后继续接收，50 次连续重连的数据完整性、会话/槽位归零、goroutine 总数及业务栈收敛。
- 慢目标不读取时，另一健康 TCP 流仍可传输；取消会解除阻塞写入。
- 故意延迟 `Open` 返回，验证无 READY 丢失；PeerConnection 保持存活时，用弱引用验证已关闭业务 session 可被 GC。
- UDP 边界和双来源隔离，未打开 UDP 即使持续保活也在期限内关闭；地址参数、本机来源过滤和公告改写。

竞态检测需本机 C 编译器，仅开发测试使用；发布 exe 关闭 CGO。测试不会连接公网，也不会申请 Cloudflare TURN 凭证。

实际组播依赖网卡和防火墙，默认跳过：

```powershell
$env:LANLINK_MULTICAST_INTERFACE = 'WLAN' # 改为本机网卡名
go test ./core/service/portforward -run TestMinecraftMulticastRelay -v -count=1
Remove-Item Env:LANLINK_MULTICAST_INTERFACE
```

该测试经过 Host 自动选端口、DataChannel 和 Guest 定时改写重播，再按公告来源地址连接 Guest，完成 ping/pong。停止原始公告后，测试还验证 Host 目标过期以及同机重播不会被当成新目标。公网、Cloudflare TURN 和实际 MC 双机验收见 `docs/manual-test.md`。
