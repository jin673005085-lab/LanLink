# Wintun 虚拟局域网

网卡由 Windows 平台适配器配置为 MTU 1200、IPv4 `/24`，接口 metric 5。房间 DO 负责分配和同步 IPv4。每对成员只用一条无序零重传的 DataChannel。IPv4 单播沿用原始帧。子网广播、有限广播和 IPv4 组播使用带来源地址的帧群发，接收后仅向本地网卡注入原包。仪表盘可开启虚拟局域网，CLI 用 `--vlan`。测试步骤见 [虚拟局域网验收](../../../docs/vlan.md)。

发布版面向 Windows amd64。`assets/wintun.dll` 来自 Wintun 官方 0.14.1 ZIP，签名发布者为 WireGuard LLC，DLL SHA-256 为 `E5DA8447DC2C320EDC0FC52FA01885C103DE8C118481F683643CACC3220DAFCE`。许可证与 DLL 一同内置并释放至 `%ProgramFiles%\LanLink-Wintun-0.14.1`。重新加载前与内置内容校验。退出房间释放网卡、路由和本次防火墙规则，复用已校验的 DLL 缓存。
