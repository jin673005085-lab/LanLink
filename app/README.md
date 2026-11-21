# 应用层

当前只有 Windows CLI，入口为 `app/cli/main_windows.go`。可发布文件仅一个 `lanlink.exe`，不需要管理员或驱动。

阶段 2 命令（先按根目录文档部署 Worker）：

```powershell
lanlink.exe host --signal https://你的域名 --mc=false
lanlink.exe join 123456 --signal https://你的域名 --mc=false
```

两端显示连接类型与 ping RTT；两端加 `--force-relay` 验证 TURN 中继。房间码可以放在参数前后，旧的 `join -room 123456`、`-relay-only` 仍可用。开启 MC 发现并省略 `--target` 或 `--tcp` 时，房主会从本机 Minecraft Java 公告自动选择端口。使用 `--help` 查看完整说明。

## 阶段 3：隧道

```powershell
lanlink.exe host --signal https://你的域名 --target 127.0.0.1:25565 --mc=false
lanlink.exe join 123456 --signal https://你的域名 --listen 127.0.0.1:25565 --mc=false
```

两端加 `--udp` 可同时转发同端口 UDP；旧 `--tcp`、`--listen 25565` 和房主 `--udp 19132` 兼容。MC 自动发现需要访客监听公告来源的本机网卡地址，使用 `--listen 0.0.0.0:25565`（仍拒绝非本机来源），或直接连接回环地址。两端必须使用同一新版 exe，TCP 子协议已升级为带 HELLO/credit 的 `/v2/` 标签。

集成验收：`go test ./core/service/portforward -v -count=1`；双向各 100 MiB、连续 50 次连接、半关闭、背压/取消、慢流隔离、UDP 来源隔离和业务对象回收。详见 `docs/manual-test.md`。

阶段 5A 的 Wails v2 GUI 位于 `app/gui`。构建与手动验证见 [GUI 指南](../docs/gui.md)。

