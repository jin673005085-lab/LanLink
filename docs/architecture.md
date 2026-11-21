# 架构与阶段

## 阶段 1：Cloudflare Worker；阶段 2：Go CLI；阶段 3：隧道（本次交付）

```text
app/cli (Windows)
  ├── core/transport
  │    ├── HTTPS / WSS ── worker/SQLite Durable Object
  │    └── Pion PeerConnection + ICE + DataChannel
  └── core/service/portforward
       ├── TCP: 每连接一个可靠有序 DataChannel
       ├── UDP: 每来源一个无序零重传 DataChannel
       └── MC Java: 组播 → DataChannel → 本机重播

访客本机游戏 → 本地监听 → DataChannel → 房主 → 127.0.0.1:固定端口
```

文件范围：`core/transport` 的 HTTP、协议、成员、控制通道和恢复逻辑及测试；`core/service/portforward` 与测试；`app/cli`；`app/build.ps1`；`worker` 的服务、配置和测试；`docs`。

`transport` 不理解端口或以太网帧，只负责成员、ICE、PeerConnection 与 DataChannel。`service/portforward.Network` 是小接口，应用把 `Room` 传入业务；业务按通道标签分流。房间所有成员两两连接，使用成员 ID 的字典序决定唯一 offer 发起方，避免 glare。V1 访客之间不接受转发业务。

## 阶段 5–8：GUI、多人连接与虚拟网卡

`app/gui` 使用 Wails 与 StateHub。`core/service.Service` 统一 DataChannel 分发和关闭，`Room.OpenStream(peer, reliable)` 暴露可靠或无序零重传通道。端口转发仍为每条 TCP 连接创建独立通道。

`core/service/vlan` 为房间创建 Windows Wintun 网卡。房间 DO 在 `10.26.0.0/16` 中分配共用的 `/24`，收到新的冲突范围时同步全房间地址。客户端每对成员用一条不可靠 DataChannel 双向传输 IPv4 单播，核对源和目的虚拟 IP 后写入网卡。具体测试见 [虚拟局域网验收](vlan.md)。

## HTTP / WebSocket 协议

生产信令根地址仅接受 HTTPS，本机开发允许 HTTP。响应不缓存。

| 路径 | 用途 |
| --- | --- |
| `POST /rooms` | 创建随机六位码，返回 `v:1, room, hostToken` |
| `GET /ws?room={code}&role=host&v=1` WebSocket | 房主通过 `Authorization: Bearer hostToken` 加入 |
| `GET /ws?room={code}` WebSocket | 用房间码加入，默认 guest / v1 |
| `POST /turn-credentials` | Bearer 成员 token；JSON `{v:1,room:"六位码"}`；返回一小时 ICE 配置 |
| `GET /whoami` | 返回 `v:1,ip,country,asOrganization` |
| `GET /health` | 健康检查 |

入房无需再发送应用层 join：WebSocket 升级即提出加入，服务端首条消息为：

```json
{"v":1,"type":"join","room":"123456","self":"成员ID","host":"房主ID","token":"临时成员凭证","peers":[{"id":"其他成员ID","role":"host"}]}
```

其他成员收到 `{"v":1,"type":"join","peer":{"id":"新成员ID","role":"guest"}}`。

客户端发送带 `v:1` 的 `offer/answer/ice`；主动退出发送 `leave`：

```json
{"v":1,"type":"offer","to":"成员ID","sdp":{"type":"offer","sdp":"..."}}
{"v":1,"type":"answer","to":"成员ID","sdp":{"type":"answer","sdp":"..."}}
{"v":1,"type":"ice","to":"成员ID","candidate":{"candidate":"...","sdpMid":"0","sdpMLineIndex":0}}
{"v":1,"type":"leave"}
```

服务端校验同房目标，剔除其他字段并写入可信 `from`。对方退出后迟到的 ICE 由服务端丢弃。主动退出广播 `{"v":1,"type":"leave","from":"成员ID","reason":"left"}`，房主主动退出会结束本局。普通 WebSocket close 保留两分钟恢复宽限，超时广播 `reason:"timeout"`；客户端保留仍连通的 P2P。最后一人离开后两小时清理，在线房间不固定到期。错误统一为含 `v:1` 的中文 error/message。

恢复使用 `GET /ws?room={code}&role={role}&v=1&resume={selfID}`，通过 `Authorization: Bearer {成员token}` 验证，令牌不放在 URL。恢复首条 `join` 保持原 `self/token/host`，返回在线及宽限中的成员；旧 socket 不能删除替代会话。在线成员使用 Hibernation attachment，离线恢复记录存 SQLite，跨休眠仍可恢复。在线及宽限成员合计最多八人。

## ICE 与数据

固定 STUN：`stun:stun.cloudflare.com:3478`、`stun:stun.miwifi.com:3478`。额外 TURN 地址和短期用户名/密码由 Worker 从 Cloudflare 官方接口取得。ICE 策略默认 all：候选同时收集，优先可用直连，失败时 ICE 自动使用 relay，不在 Worker 传送任何游戏数据。`--force-relay`（兼容 `-relay-only`）强制 relay 候选，用于单独验收中继。

TURN 凭证严格一小时。客户端在 TTL 一半时刷新配置供后续协商使用；更新配置不保证既有 Pion TURN allocation 换用新凭证。ICE 失败时由唯一 offer 方带退避执行 ICE restart。信令读写失败只触发原身份重连，不关闭已建立的 PeerConnection；恢复后对账成员并重新协商需要恢复的连接。恢复窗口过期后仍保留可用 P2P，但不能保证继续管理房间，必要时重新建房。真实 Cloudflare 一小时以上长局仍须验证，不承诺已中断游戏 TCP 的透明续传。

可靠有序控制 DataChannel `lanlink/control/v1` 由 transport 保留，用于双方 ping/pong 和本机单调时钟计算 RTT，不交给业务层；业务数据仍使用各自独立通道。

动态业务 DataChannel 不重复进行 SDP 协商，初始可靠控制通道提前建立 SCTP。阶段 3 的 TCP 子协议使用 `lanlink/pf/tcp/v2/` 标签，以 Guest HELLO → Host READY 消除早到消息竞争；每方向 32 帧 credit 配合 BufferedAmount 高低水位，防止慢 TCP 目标耗尽 SCTP 共享接收窗。关闭时清空业务回调引用而不重置 Pion 事件处理器。转发帧、流控、FIN/ACK、UDP 打开期限细节见 `core/service/portforward/README.md`。MC Java 公告经单独的可靠有序 `lanlink/pf/mc/v1` 通道发送。房主可从本机新鲜公告自动选择回环 TCP 目标。访客改写 AD 端口，每 1.5 秒经可用 IPv4 组播网卡在本机重播。

参考：[Pion 项目](https://github.com/pion/webrtc)、[Cloudflare TURN 凭证](https://developers.cloudflare.com/realtime/turn/generate-credentials/)、[DO WebSocket Hibernation](https://developers.cloudflare.com/durable-objects/best-practices/websockets/)。

## 阶段 7 传输与服务边界

每个活跃成员对共用一条 PeerConnection，由成员 ID 排序选定 offer 方。`Room.OpenStream(peer, reliable)` 复用该连接创建消息通道，接收端经 `Config.OnStream` 分派。`true` 使用可靠有序传输，`false` 使用无序、零次重传。上层在回调内注册接收处理器，并按消息边界处理数据。

`core/service.Service` 定义通道归属、接收和关闭。CLI 与 StateHub 用同一套同步分派，端口转发和公告继续使用原标签与协议。虚拟网卡可通过这个边界接入。
