# LanLink 虚拟局域网验收

适用于 Windows amd64 的 LanLink 0.10.4。两台电脑都运行同一版，启动时同意 Windows 管理员提示。发布 EXE 已内置 Wintun。默认信令域名已部署支持虚拟局域网的 Worker。使用自己的 Worker 时，按 [Worker 部署](deploy.md) 更新并保留现有 TURN Secrets。

## 两台电脑联机

1. 双方打开仪表盘，开启「虚拟局域网」。首次开启会显示管理员权限提示。要让游戏数据始终走 P2P，双方均在「连接策略」选择「仅直连」。请在入房前完成设置。
2. 一方创建房间，另一方输入六位房间码加入。等成员卡显示「直连」后，点击成员旁的复制按钮取虚拟 IP。后续成员若与当前网段冲突，房间会整体换段，已有游戏连接需要用新 IP 重连。
3. 双方到「工具 → 虚拟网卡诊断」，检查网卡、实际 IPv4 地址、房间 `/24`、`224.0.2.60/32`、Windows 网络类别和成员 Ping。也能在 PowerShell 用 `ping -4 -n 20 <对方虚拟IP>` 复测。
4. 房主在 Minecraft Java 选择「对局域网开放」，访客刷新多人游戏列表。若找不到世界，用「直接连接」输入房主虚拟 IP 和 Minecraft 显示的端口。若直连成功但未出现公告，先确认两边都使用同版客户端，重开多人游戏界面或重启游戏，让游戏重新选择或加入组播接口。绑定物理网卡的游戏可能需要显式选择 `LanLink`。

虚拟模式转发已经进入 `LanLink` 网卡的子网广播、`255.255.255.255` 和 IPv4 组播。`224.0.2.60/32` 有专用路由，其他广播和组播仍取决于系统路由与游戏的接口选择。端口转发模式继续使用独立的「公告转发」开关。

「网络 → 过滤局域网噪音」默认开启，可在房间内开关并在下次启动恢复。过滤 UDP 目的端口 `137/138`、`1900`、`5353`、`5355`，Minecraft 公告 UDP `4445` 可继续通过。开启后受这些协议影响的游戏发现可以关闭降噪再测。

CLI 可用默认自动策略开启虚拟局域网。在管理员 PowerShell 中运行，无需信令代理的一端可省略 `--proxy-port 7897`。

```powershell
.\dist\lanlink.exe host --vlan --proxy-port 7897
.\dist\lanlink.exe join 123456 --vlan --proxy-port 7897
```

GUI 访问自定义信令域名有困难时，可在「网络」填写本机 HTTP 代理端口 `7897` 并保存。该端口代理 Worker HTTPS 和 WSS，游戏流量沿成员间的连接传输。「仅直连」不会为房间申请 TURN 凭证，游戏数据走成员间的 P2P 路径。

如果成员一直显示「连接中」或「失败」，先确认两边运行同一版，并完成以下测试：

1. 两端在同一 Wi‑Fi 下启用虚拟局域网和「仅直连」，用成员卡上的虚拟 IP 互相 `ping`。成员显示「直连」而 `ping` 超时，继续查虚拟网卡诊断、路由和 ICMP 防火墙。
2. 回到平时各自的网络，保持「仅直连」重试。「记录 → 日志」的「建链诊断」会显示双方的候选类型和地址族、已通过的候选对以及 ICE/DTLS 状态。让双方各导出一份日志，使用相近时间的记录排查。
3. 两端离房切换到「仅中继」，新开一个房间验证兜底链路。仪表盘「TURN 分配」变绿只说明本机取得了中继地址。成员显示「中继」且能 `ping` 才代表双方中继和虚拟 IP 都能用。

LanLink 为虚拟网卡添加限于房间网段和该接口的规则。Windows 网络类别沿用系统现有设置。若公司策略或单独的阻止规则导致超时，在「工具」查看实际结果。自行添加的测试规则需要自行删除。

## 测吞吐和丢包

在 A 的管理员 PowerShell 将 `10.26.0.2` 换成 A 的实际虚拟 IP，再启动服务端。测试 `-B` 将监听限制在虚拟地址。

```powershell
iperf3.exe -s -B 10.26.0.2
```

在 B 运行以下三条命令，目标同样替换为 A 的虚拟 IP。记录双方使用的直连或中继路径。UDP 用 1000 字节负载，以接收端的丢包率为准。

```powershell
iperf3.exe -c 10.26.0.2 -t 30
iperf3.exe -c 10.26.0.2 -t 30 -R
iperf3.exe -c 10.26.0.2 -u -b 10M -l 1000 -t 30
```

退房前检查地址、MTU、metric、房间路由、组播专用路由和 LanLink 防火墙规则。退房后再执行，确认它们已移除。GUI 关闭窗口会隐藏到托盘，清理请通过「离开房间」或点击托盘「退出」，CLI 使用 Ctrl+C。保留受保护的内置 DLL 缓存供下次启动。

```powershell
Get-NetIPInterface -InterfaceAlias LanLink -AddressFamily IPv4
Get-NetIPAddress -InterfaceAlias LanLink -AddressFamily IPv4
Get-NetRoute -InterfaceAlias LanLink -AddressFamily IPv4
Get-NetFirewallRule -PolicyStore PersistentStore -Name LanLink-VLAN-Inbound,LanLink-VLAN-Outbound -ErrorAction SilentlyContinue
```

若系统强制终止进程，持久防火墙规则可能残留。下次配置虚拟网卡时会重建 LanLink 自己的规则，也可在确认没有 LanLink 房间后，从管理员 PowerShell 删除这两条规则。

## 本机自动测试

先在 `worker` 目录启动 `npm run test:serve`，再回到仓库根目录执行以下命令。本测试用真实 Worker 和三条 PeerConnection，Wintun 读写端用内存替代。它检查整房换段、三人单播与群发、原始包内容、降噪、防环、源地址校验和退房清理。

```powershell
$env:LANLINK_VLAN_E2E_SIGNAL = 'http://127.0.0.1:18787'
go test -race ./core/service/vlan -run TestVLANWorkerMesh -count=1 -v
```

真实网卡的单机测试在管理员 PowerShell 运行，检查接口参数、换段、实际诊断和退出清理。

```powershell
$env:LANLINK_TEST_WINTUN = '1'
go test ./core/service/vlan -run TestWindowsAdapterLifecycle -count=1 -v
Remove-Item Env:LANLINK_TEST_WINTUN
```

若要复查正式 Worker，可用以下命令。网卡仍由内存模拟，涵盖公网信令和真实 DataChannel。此例验证三对成员实际使用直连。也可以移除 `LANLINK_VLAN_E2E_DIRECT_ONLY` 并设置 `LANLINK_VLAN_E2E_RELAY_ONLY=1` 来验证仅中继。

```powershell
$env:LANLINK_VLAN_E2E_SIGNAL = 'https://lanlink.example.com'
$env:LANLINK_VLAN_E2E_PROXY_PORT = '7897'
$env:LANLINK_VLAN_E2E_DIRECT_ONLY = '1'
go test ./core/service/vlan -run '^TestVLANWorkerMesh$' -count=1 -v -timeout=95s
```
