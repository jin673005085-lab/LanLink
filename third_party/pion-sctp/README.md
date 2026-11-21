# Pion SCTP v1.12.0

本目录固定 Pion SCTP v1.12.0 的构建源码与 MIT 许可证。LanLink 在长连接中持续创建和关闭 DataChannel。SCTP 重组队列在消费或丢弃消息时清空对应的指针槽位，避免已读的数据被关闭的 DataChannel 间接保留。

修改集中在 `reassembly_queue.go`。更新上游版本时先复跑 `go test github.com/pion/sctp -run TestLanLinkReassemblyReleasesReadData` 和 LanLink 四小时挂机测试，再决定是否移除 `go.mod` 中的本地替换。Pion 仍会在单个 PeerConnection 存活期间保留关闭通道的元数据与 ID。
