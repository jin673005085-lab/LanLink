# 部署与构建

## Cloudflare

阶段 1 的完整小白级步骤、可复制的配置与 curl/wscat 命令见 [Worker 部署与验收指南](../worker/README.md)。当前协议为 v1，路径是 `/ws`、`/turn-credentials`、`/whoami`，凭证一小时；旧 `/v1/rooms/...` 接口已替换。

需要一个 Cloudflare 账号、可用的 Workers/SQLite Durable Objects 配额，以及可用于 Worker 自定义域名的 DNS 区域。TURN 中继可能产生流量费用，请在 Cloudflare 控制台设置预算提醒。

1. 在 Cloudflare Realtime TURN 控制台创建 TURN key，保留 **TURN key ID** 和该 key 的 **API token**。不要把普通账户全权限 API token 分发给客户端。
2. 进入 `worker`，执行 `npm ci`、`npx wrangler login`。
3. 按 `worker/README.md` 修改 `wrangler.jsonc` 的域名配置，使用你的实际域名。配置中的示例域名不可直接使用。
4. 先执行 `npx wrangler deploy` 创建 Worker 与 DO，再设置服务端 secrets：

```powershell
npx wrangler secret put TURN_KEY_ID
npx wrangler secret put TURN_API_TOKEN
```

输入值时不要粘贴到源码、命令参数或聊天里。

5. 执行 `npm run typecheck`、`npm test`、`npm run test:integration`、`npx wrangler deploy --dry-run`，再执行 `npx wrangler deploy` 应用自定义域名。首次部署配置中的 `new_sqlite_classes` 创建 SQLite DO；后续不要修改已部署迁移的 tag，新增迁移应增加新 tag。
6. 检查 `https://你的域名/health`。没有 TURN secrets 时服务会明确拒绝凭证请求，CLI 不会假装提供中继。

长期 TURN API token 仅存放于 Worker secret；exe、前端、构建参数里都没有它。域名不是秘密，可编译进 exe。

## 编译 Windows 单 exe

在项目根目录使用 Go 1.24+：

```powershell
go test ./...
go vet ./...
.\app\build.ps1 -SignalURL https://lanlink.example.com
.\dist\lanlink.exe help
```

输出为 `dist/lanlink.exe`，Windows amd64，CGO 关闭。CLI 内置 Wintun，发布脚本需要 `windres.exe`。启动时由 Windows 请求管理员权限。

本机已有便携 Go 时，可先把它加入当前 PowerShell 的 PATH（无需管理员）：

```powershell
$env:PATH = 'D:\Documents\插件\go-runtime\portable\go\bin;' + $env:PATH
```

阶段 2 的会话恢复需要同步部署新版 Worker；旧 Worker 不支持 `resume` 认证。新增 SQL 表由 DO 构造函数创建，仍使用原 SQLite DO 绑定，不增加 DO 类或修改已应用的迁移 tag。

也可不编译域名，然后运行时加 `-signal`，或设置当前进程的 `LANLINK_SIGNAL_URL`。优先级：命令参数 > 环境变量 > 编译默认值。

## 本机开发

Worker 用 `npm run dev` 启动，开发 secrets 参考 `worker/.dev.vars.example`，真实 `.dev.vars` 不入版本控制。CLI 指定 `-signal http://127.0.0.1:8787`。公网 HTTP、带用户名密码的 URL、子路径 URL 都会被拒绝。

`worker/test/serve.mjs` 是隔离的联调工具：mock 的 TURN 凭证只能测本机直连，不能验证真实 Cloudflare TURN，也不可部署为生产配置。
