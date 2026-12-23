# 随行号本机检查

仅供模式切换脚本使用。依赖本机已部署的随行号和 HiDeck。读取已运行的 voice-web 选定的模块，使用随行号的本机客户端查找设备并查询通话。固定回环地址，拒绝代理和重定向。无通用 AT 入口，不返回设备数据或凭据。程序以进程状态表示成功或失败。

[upstream.go](https://github.com/callmepopo/Suixinghao/blob/c26e68a6ca3ce6071948a29ae783a857e12efd5e/server/upstream.go) 来自随行号 server-v0.2.0，保持上游文件原样，见 [MIT 许可](LICENSE.suixinghao)。SHA-256 为 `58b155c75efcca177c32c482f5103db8de9e9135a98e474a97fc177c6ab06c8f`。独立 Go 模块和 vendor 保留其 YAML 依赖，不改变 AirSIM 的依赖锁。
