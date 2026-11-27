# LanLink 0.10.5 · Windows 校园网 IPv4 直连复测

## 双端冷启动验收

1. 两端都启动 0.10.5。旧版本没有保存直连策略，首次升级请在「网络」选「仅直连」，开启「仅 IPv4 模式」，保持「虚拟局域网」关闭，按原配置填写本地 HTTP 代理端口。保存后记下「直连 UDP 首选端口」，默认 `42820`。两台机器可以使用相同端口。
2. 双方重启 Windows，待校园网和本地信令代理就绪，打开 LanLink。先核对保存的设置，再由一端建房，另一端输入房间码加入。实际 UDP 端口在发现对端并创建 ICE 连接时记录。
3. 在双方「记录」中核对 `策略 direct`、`网络 [udp4]`、采集和排除的网卡、首选及实际 UDP 端口。首选端口占用时会尝试后续七个端口，再请求系统分配。出现虚拟网卡兜底警告时，核对日志列出的接口是否确实承担校园网流量。
4. 成功标准是两端均显示 `P2P 直连` 并有实际游戏数据。若仍失败，双方在「记录」选「导出联机诊断」，保留同一次建房到 ICE 重启的完整时间线。每一方单独诊断 STUN 成功只能说明能到达 STUN 服务。

| 日志证据 | 可据此判断 |
|---|---|
| 在出现「信令已接通」前失败 | 看建房或 WebSocket 的失败阶段、尝试次数、耗时和错误分类。「日志」中另有同次错误的原文。若仍稳定出现在约 5 秒，用时间戳对照本地代理 CONNECT 记录。 |
| 同一网卡、相同本地端口，两台 STUN 返回相同公网 IP 和不同端口 | 观察到了随目的端变化的外部端口。单看 `srflx/IPv4×2` 无法区分它与两块本地网卡各产生一个映射。 |
| `RequestsSent > 0` 且 `ResponsesReceived = 0` | Pion 对候选对发出了连通性检查，截至该次采样没有收到响应。结合两端同期日志检查入站路径。单端计数不能定位是哪侧 NAT 或防火墙丢包。 |
| `RequestsSent = 0` | 先看本端和对端候选是否到齐、`待 SDP` 数量，并对照双方的代次摘要。一次瞬时采样不能判定故障。 |
| 有已选定候选对，随后显示 `P2P 直连` | ICE 已选路。用实际游戏端口验证业务流量。映射通过承载它的 host 套接字收包，因此本端选中的类型也可能显示 `host`。 |

## 已确认的代码问题

- **候选跨代。** 旧代码用「有没有远端 SDP」决定是否缓存。ICE restart 时旧 SDP 仍然存在，先到的新代候选会被交给旧 SDP。现在按 ufrag 区分当前代、等待 SDP 的下一代和已退役代，保留本代映射供重发。
- **冷启动。** 旧 GUI 只恢复代理端口与 VLAN 降噪。新 GUI 也恢复信令地址、策略、VLAN 模式、IPv4 选项和首选 ICE 端口。原故障日志已显示 `direct`，该次尝试还需要结合 ICE 数据判断。
- **套接字与网卡。** 原端口转发路径缺少网卡筛选。现在优先使用有合格单播地址的非虚拟接口。仅直连时，在每个入选地址上绑定同一个本地端口，STUN 探测和 ICE 收发使用同一个 UDP 套接字。Pion v4.2.26 的 `SetICEUDPMux` 只配置 host mux，因此单纯开启该设置仍可能用另一个随机端口收集 srflx。
- **信令预算。** 可确定的冲突在 `SignalClient` 的 15 秒 HTTP 客户端与 `Room.dialSignal` 的 20 秒握手预算。现在建房总预算 15 秒，WebSocket 升级与读取首帧共享 20 秒。建立 HTTP 连接前的可重试失败最多再试一次，退避 350 毫秒。收到 429 或建房请求可能已经抵达服务端时直接报告失败。
- **精确 5 秒。** `core/transport/ice_diagnostics.go` 的 5 秒用于首次慢连接采样，`core/service/vlan/diagnosis_windows.go` 的 5 秒用于虚拟网卡诊断命令。已检查的建房和入房调用链都没有对应的 5 秒业务截止。两次经本机 CONNECT 代理、各延迟 5.2 秒的请求均成功。当时四次 5.002–5.003 秒失败的精确来源还需要同期代理和客户端日志。

## 逐文件变更

路径相对于项目根目录。

| 文件 | 作用 |
|---|---|
| `core/transport/ice_network.go` | 所有模式选网卡和地址族，仅直连模式绑定固定 UDP 端口、调整超时，并从同一套接字查询和通告 STUN 映射。 |
| `core/transport/ice_network_windows.go` | 读取 Windows 接口描述，识别别名中看不出驱动类别的虚拟适配器。 |
| `core/transport/peer.go` | 各 peer 共享房间的网络配置，按代处理 SDP 和 trickle 候选，仅给当前代发布映射。 |
| `core/transport/ice_generation.go` | 从 SDP 和候选提取 ufrag，缓存、应用或淘汰候选，并重发本代映射。 |
| `core/transport/room.go` | 管理房间 mux 生命周期和端口配置，统一默认 STUN 列表，direct 跳过 TURN。 |
| `core/transport/http.go` | 管理建房请求预算、阶段追踪和有条件重试，保留代理 CONNECT 错误。 |
| `core/transport/recovery.go` | 入房及恢复握手统一在 20 秒预算内完成升级和首帧读取。 |
| `core/transport/ice_diagnostics.go` | 汇总候选、候选对状态、检查请求和回应数、代次及待处理数，并提供导出公网 IP 脱敏。 |
| `core/statehub/types.go` | 设置结构新增 IPv4 开关和首选 ICE 端口。 |
| `core/statehub/hub.go` | 校验网络设置、传给房间并记录连接原始错误。 |
| `core/statehub/metrics.go` | 仅直连模式给出与实际 ICE 映射和响应计数相关的诊断建议。 |
| `app/gui/proxy.go` | 使用现有原子偏好写入机制保存、恢复网络设置。 |
| `app/gui/bridge.go` | 从桌面入口读写网络设置，支持策略快捷切换的持久化，在写盘前脱敏导出内容。 |
| `app/gui/frontend/src/api/types.ts` | 定义新设置的前端字段。 |
| `app/gui/frontend/src/api/real.ts` | 从桌面桥接读取新值，并为缺少新字段的设置提供默认值。 |
| `app/gui/frontend/src/api/mock.ts` | 为演示模式提供一致的网络设置初值。 |
| `app/gui/frontend/src/pages/Pages.tsx` | 网络页可配置仅 IPv4 和 UDP 端口，工具和网络页展示测试冷却状态。 |
| `app/gui/frontend/src/App.tsx` | 网络诊断、建房及入房增加跨入口的连点保护。 |
| `core/transport/ice_network_test.go` | 覆盖网卡、地址族、端口回退与释放、同套接字双 STUN、跨代缓存、真实 ICE restart，以及只交换映射地址的数据通道。 |
| `core/transport/ice_diagnostics_test.go` | 检查状态计数、无响应提示和 IP 脱敏。 |
| `core/transport/proxy_test.go` | 使用真实本机 HTTPS/WSS 和 CONNECT 夹具测试延迟、退避和 429。 |
| `app/gui/bridge_test.go` | 验证关闭后以新 Bridge 恢复直连配置。 |
| `app/gui/frontend/tests/real.cjs` | 验证直连策略、新网络字段、快速建房和诊断连点只调用一次桥接。 |
| `app/gui/build.ps1` | 默认生成 0.10.5 前端与 Windows EXE 版本资源。 |

## 验证与产物

`go test ./... -count=1` 覆盖 7 个包。固定端口、真实 ICE restart、仅直连通道和代理重试的定向用例通过 `-race`。本机端口转换夹具只向对端通告一个 STUN 映射地址，连续三次通过 WebRTC 数据通道传送应用数据。Edge 的 `real.cjs` 与 `smoke.cjs`、TypeScript 检查和 Vite 生产构建均已通过。

修复版为 `dist/LanLink-GUI.exe`，Windows amd64 产品版本 `0.10.5`。SHA-256 为 `369403A884ACE7F6CCDC7A25B67BC47DAD573B8B73CFBE6CA86C131CE8D71078`。原版备份为 `dist/LanLink-GUI-0.10.4.exe`。实际两端校园网冷启动和入站可达性需要按上面的步骤验证。
