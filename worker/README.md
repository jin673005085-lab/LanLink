# 阶段 1：Cloudflare 信令（TypeScript，协议 v1）

本目录提供可部署 Worker：每房一个 SQLite Durable Object，使用 WebSocket Hibernation API，最多八人。只中转 SDP/ICE 信令，不保存或传输游戏数据。最后一人离开后两小时清理房间记录，在线房间不会按固定时长关闭。

文件：`src/index.ts` 是唯一运行时源码；`wrangler.jsonc` 配置绑定/迁移/域名；`tsconfig.json` 用于严格类型检查；`test` 包含边界、真实 workerd/SQLite/WebSocket 测试。生产运行时没有第三方依赖。

## 从零部署

### 1. 准备电脑和域名

1. 安装 Node.js，推荐当前 LTS 版本（至少 22.13），安装时保留 npm 选项。打开一个新的普通 PowerShell，运行 `node --version`、`npm --version`。
2. 注册并登录 [Cloudflare 控制台](https://dash.cloudflare.com/)。账号需要能使用 Workers 和 SQLite Durable Objects；按控制台提示启用相关产品，费用以自己的账户显示为准。
3. 如果还没有域名，可先用部署后显示的 `workers.dev` 地址验证。绑定自定义域名则需要你拥有域名，并将这个域名添加到 Cloudflare，按提示在域名注册商替换 nameservers；等待 Cloudflare 显示区域状态 **Active**。
4. 以下均在 PowerShell 中操作。若系统阻止 `npm.ps1`/`npx.ps1`，改用 `npm.cmd`/`npx.cmd`，无需修改整机执行策略。

### 2. 安装并先做本机检查

```powershell
cd 'D:\Documents\插件\LanLink\worker'
npm ci
npm run typecheck
npm test
npm run test:integration
npx wrangler deploy --dry-run
```

`--dry-run` 仅打包，不发布。测试的 Cloudflare TURN 上游是 mock，不产生真实 TURN 流量。测试可能打印 Node TypeScript 转换功能的 ExperimentalWarning，不影响检查结果。

### 3. 登录并创建 Worker

```powershell
npx wrangler login
npx wrangler deploy
```

第一个命令打开浏览器，登录你自己的 Cloudflare 账号并授权 Wrangler。第二个命令创建 Worker 与 SQLite DO；记下终端显示的 `https://lanlink-signaling.你的账号.workers.dev`。

`wrangler.jsonc` 已有以下关键配置，不要改绑定名：

```jsonc
{
  "name": "lanlink-signaling",
  "main": "src/index.ts",
  "compatibility_date": "2026-11-10",
  "workers_dev": true,
  "durable_objects": {
    "bindings": [
      { "name": "ROOMS", "class_name": "Room" },
      { "name": "GATE", "class_name": "Gate" }
    ]
  },
  "migrations": [{ "tag": "v1", "new_sqlite_classes": ["Room", "Gate"] }]
}
```

`Room` 存房间元数据，`Gate` 做跨边缘节点的 IP 限流。`new_sqlite_classes` 指定 SQLite 版 DO；迁移 tag 与 JSON 信令的 `v` 是两件事。首次部署后不要随意删除/修改已应用的迁移；后续新增结构需另加迁移 tag。

### 4. 设置 TURN secrets

在 Cloudflare 的 **Realtime → TURN** 中创建 TURN key，拿到 key ID 和该 key 的 API token。然后运行：

```powershell
npx wrangler secret put TURN_KEY_ID
npx wrangler secret put TURN_API_TOKEN
```

每次只在交互提示中输入对应值。不要写入 `wrangler.jsonc`、Go 源码、exe 或命令参数。Worker 用 API token 调用官方接口，按 `{ "ttl": 3600 }` 为在线成员签发一小时凭证。

### 5. 绑定自定义域名

当前配置已将 `lanlink.example.com` 声明为 Worker 的自定义域名。

1. 确认 Worker 所在账号能够管理该域名所属的有效 Cloudflare 区域。若同名 DNS 记录已存在，先核实它的用途。
2. 运行 `npx wrangler deploy`，并在 **Workers & Pages → lanlink-signaling → Settings → Domains & Routes** 中检查绑定。等待证书生效。
3. 执行 `curl.exe -i https://lanlink.example.com/health`，应收到 HTTP 200 与 `{"v":1,"ok":true}`。

若要迁移到另一个域名，修改 `wrangler.jsonc` 中的 `routes[].pattern`，使用纯主机名。客户端可在「网络」更新信令地址。

## curl / wscat 手动验证

以下是 **Windows PowerShell** 命令，请使用 `curl.exe`，避免旧版 PowerShell 将 `curl` 当成另一个命令。先替换域名：

```powershell
$base = 'https://lanlink.example.com'
curl.exe -i "$base/whoami"
$room = Invoke-RestMethod -Method Post -Uri "$base/rooms"
$room
$wsBase = $base -replace '^https:', 'wss:'
```

`/whoami` 例如返回 `{"v":1,"ip":"你的出口IP","country":"JP","asOrganization":"运营商"}`。IP 取 Cloudflare 的 `CF-Connecting-IP`，其他字段取 `request.cf`；缺失的字段返回 null。本地 Miniflare 可能填充模拟的 cf 信息，应以部署后的 Cloudflare 边缘结果验收。

房间响应有 `v`、随机六位 `room`、临时 `hostToken`。房间码保留前导零，必须始终当字符串使用。

**终端 A：房主**（紧接上面的变量执行）：

```powershell
npx --yes wscat -c "$wsBase/ws?room=$($room.room)&role=host&v=1" -H "Authorization: Bearer $($room.hostToken)"
```

应立即收到 `join`：包含本人的 `self`、`host`、本次会话 `token` 与其他成员列表。终端 A 保持连接。

**终端 B：访客**（将房间码替换成 A 的六位码）：

```powershell
npx --yes wscat -c 'wss://lanlink.example.com/ws?room=123456'
```

省略 role 默认 guest，省略查询版本默认 v1。B 收到自己的 join，A 收到新成员 join。复制 A 的 `self`，在 B 的 wscat 提示符输入以下单行 JSON（替换 `to`）：

```json
{"v":1,"type":"offer","to":"A的self UUID","sdp":{"type":"offer","sdp":"v=0\r\n"}}
```

A 应收到同一 offer，`from` 是 B 的真实成员 UUID。此 SDP 只用于验证信令转发，不是能建立 WebRTC 的完整 SDP。在 A 输入以下消息回给 B（替换 `to`）：

```json
{"v":1,"type":"answer","to":"B的self UUID","sdp":{"type":"answer","sdp":"v=0\r\n"}}
{"v":1,"type":"ice","to":"B的self UUID","candidate":{"candidate":"candidate:1","sdpMid":"0","sdpMLineIndex":0}}
```

只有 `offer/answer/ice` 能被转发；自带 `from` 会被覆盖，其他字段被丢弃。发送 `data`、客户端 `join/leave`、缺失或错误的 `v` 会收到中文 error 并断开该会话。退出 wscat 用 Ctrl+C，其他成员收到服务端 leave。

**终端 C：获取一小时 TURN**。保持 B 在线，使用它 join 消息里的会话 `token`（不是 hostToken，也不是长期 API token）：

```powershell
$base = 'https://lanlink.example.com'
$sessionToken = Read-Host '粘贴在线成员 join 中的 token'
'{"v":1,"room":"123456"}' | curl.exe -i -X POST "$base/turn-credentials" -H 'Content-Type: application/json' -H "Authorization: Bearer $sessionToken" --data-binary '@-'
```

应 HTTP 200，返回 `{ "v":1,"ttl":3600,"iceServers":[...] }`，TURN 项带 `username/credential`。响应禁止缓存，不含 Worker 的长期 API token。60 秒内重复签发会返回 429；成员退出后旧会话返回 401。未配 secrets 返回 503；上游签发故障返回 502。

其他错误测试：

```powershell
curl.exe -i "$base/whoami?v=2"  # 426：不支持的协议版本
curl.exe -i "$base/ws?room=abc" # 400：房间码非法
curl.exe -i "$base/ws?room=123456" # 426：缺少 WebSocket Upgrade
'{"v":1,"room":"123456"}' | curl.exe -i -X POST "$base/turn-credentials" -H 'Content-Type: application/json' --data-binary '@-' # 401：无在线成员凭证
```

主动退出：在 wscat 中发送 `{"v":1,"type":"leave"}`，其他成员立即收到 `leave`（`reason:"left"`），成员失去续签和恢复权限。仅关闭 socket 则保留两分钟恢复宽限，超时发送 `reason:"timeout"`。

阶段 2 会话恢复：连接 `$wsBase/ws?room=六位码&role=guest&v=1&resume=原selfID`，加 `-H "Authorization: Bearer 原成员token"`。房主恢复也使用原成员 token，不能用 hostToken 冒充。首条 join 的 self/token 保持不变，peers 包含在线及宽限中的成员。不要把令牌填入 URL、日志或共享截图。恢复仅在两分钟内有效；自动测试覆盖断线、对象重建、非法 token、身份冲突与超时。

### VLAN 信令（可选）

加入 WebSocket 时指定 `vlan=1`，可重复传入需要避开的第三个八位组，例如 `&vlan=1&vlanExclude=0&vlanExclude=1`。只接受 0–255 的十进制整数，最多 256 个参数；不接受逗号分隔。房间从 `10.26.0.0/24` 至 `10.26.255.0/24` 中选择所有 VLAN 成员（包括断线恢复期成员）均未排除的子网；无可用子网时拒绝加入（409），不会替换现有连接。排除规则仅针对这个地址池，客户端仍需自行发现本地网络冲突。

VLAN 成员首条 `join` 含 `vlanSubnet`（CIDR）、自身 `virtualIp`、在线成员 `peers`，以及 `vlanPeers`。`peers` 中 VLAN 成员附带 `virtualIp`，其他成员没有该字段。`vlanPeers` 只包含其他 VLAN 成员，字段为 `id`、`role`、`virtualIp`、`active`；没有其他 VLAN 成员时，`join` 和 `vlan` 快照仍包含 `vlanPeers: []`。断线成员在恢复期内以 `active:false` 保留，不出现在 `peers`。普通端口转发成员的 `join` 格式和离线成员列表保持原样，也不会分配 VLAN IP。

每次成员加入、恢复、断线、主动离开、过期或子网迁移，在线 VLAN 成员收到完整 `{v:1,type:"vlan",vlanSubnet,virtualIp,peers,vlanPeers}` 快照；加入者先收到 `join`，其他在线成员先收到原有 `join` 或 `leave` 通知（断线时没有 `leave`）。快照替换先前地址映射，成员顺序不固定。子网迁移保留主机位，断线恢复期保留地址和排除规则，主动离开或超时后释放。恢复时省略 `vlan` 保留此前设置；重新传 `vlan=1` 用本次 `vlanExclude` 列表替换此前规则，省略排除参数表示清空规则。房间空闲清理时释放全部 VLAN 状态。

空房清理：所有 wscat 发 leave 后记录时间；两小时内房主可用原 hostToken 返回，重新入房会取消空房计时。再次全部离开并等待两小时，再加入应收到 404。直接关闭 socket 时需先等两分钟宽限结束。只要房内仍有在线成员，即便超过两小时也不清理。

## 本地开发与限制

复制 `.dev.vars.example` 为 `.dev.vars`，填自己的开发 secrets，运行 `npm run dev`。默认 `http://127.0.0.1:8787`；WebSocket 使用 `ws://`。真实 `.dev.vars` 已忽略，不提交。

`npm run test:serve` 则在 `127.0.0.1:18787` 启动隔离的 mock TURN fixture，供 Go exe 本机直连联调；虚拟凭证不能用于真实中继，不能部署。

- 每 IP：建房 5 次/分钟、加入尝试 10 次/分钟、TURN 12 次/分钟、whoami 60 次/分钟；成员另有 TURN 60 秒冷却。固定窗口边界可连续消耗两个窗口额度，共享出口也共享额度。
- 每成员：信令 1024 条/10秒，UTF-8 单条最多 64 KiB，SDP 最多 48 Ki 字符。未知/跨房收件人直接丢弃。TURN 请求体最大 2 KiB。
- 房间元数据保存在 SQLite，在线成员存于 Hibernation attachments，离线身份在 SQLite 最多保留两分钟；唤醒后仍可恢复，SQL 不保存 SDP、ICE 或游戏数据。在线及宽限成员合计最多八人。房间清理删除元数据，不表示 Cloudflare 会删除稳定的 DO ID。IP 限流计数通常两分钟内清理。
- 六位码可被猜测，限流不能抵抗大规模分布式猜码。只分享给可信朋友，并管理自己的 TURN 费用/配额。
- 凭证严格一小时；成员离线或主动离开后不能续签，但已签凭证在到期前仍可能使用。Go CLI 已支持 ICE 失败自动 restart；仅刷新配置不能保证旧 allocation 换用新密码，真实 Cloudflare 一小时以上中继长局仍须单独验证。
- 本次协议替换了旧 `/v1/rooms/...` 路径，需使用同步重建的 Go exe，不提供旧接口别名。旧版本仍在线的客户端需重新入房。

依据官方文档：[Hibernation WebSocket](https://developers.cloudflare.com/durable-objects/best-practices/websockets/)、[TURN 凭证](https://developers.cloudflare.com/realtime/turn/generate-credentials/)、[Custom Domains](https://developers.cloudflare.com/workers/configuration/routing/custom-domains/)、[request.cf](https://developers.cloudflare.com/workers/runtime-apis/request/)。
