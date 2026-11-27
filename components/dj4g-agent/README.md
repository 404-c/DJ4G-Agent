# dj4g-agent

直连 QDC507 模组的 AT/短信服务（替代 hideck），监听 127.0.0.1:7577。

## 短信实现：照搬 AirSIM module-agent（文本模式）

参考 `AIRSIM/module/module-agent/sms.go`，**不用 PDU**：

- 初始化：`AT+CMGF=1` + `AT+CSCS="UCS2"`
- 收：常驻串口收 `+CMTI: "SM",<idx>` → `AT+CPMS="<mem>"` + `AT+CMGR=<idx>`
  文本模式解析（发件人/内容/时间戳都是 UCS2 hex），SM 和 ME 两个存储区都读；
  启动时用 `AT+CMGL="ALL"` 全量校准，之后每 60 秒兜底一次。
- 发：`AT+CSMP=17,167,0,8`，内容按 UCS2 70 字符切片，
  `AT+CMGS="<UCS2 hex 号码>"` → 等 `>` → 发 UCS2 hex + Ctrl-Z。
- 删除：App ack 后 `AT+CPMS="<mem>"` + `AT+CMGD=<idx>`，
  短信在模组里保留到 App 确认，不会被提前清掉。
- 长短信：文本模式由模组负责，不再自己拼 PDU。

串口：常驻独占 `ttyUSB2`（模组的 `+CMTI` 只从 ttyUSB2 上报），
读循环同时处理命令响应和 URC；`ATE0` 关回显。

## 构建

```sh
GOOS=linux GOARCH=arm64 CGO_ENABLED=0 go build -trimpath -ldflags "-s -w" -o dj4g-agent .
```

部署：替换 `/root/dj4g-agent`，`/etc/init.d/dj4g-agent restart`。
