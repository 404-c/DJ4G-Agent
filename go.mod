module airsim.local/mu300

go 1.26.3

require (
	github.com/damonto/euicc-go v1.2.0
	github.com/gorilla/websocket v1.5.3
	github.com/grandcat/zeroconf v1.0.0
	github.com/iniwex5/quectel-qmi-go v0.0.0-00010101000000-000000000000
	github.com/warthog618/sms v0.3.0
)

require (
	github.com/cenkalti/backoff v2.2.1+incompatible // indirect
	github.com/damonto/wwan-go v0.0.1 // indirect
	github.com/iniwex5/netlink v1.3.3 // indirect
	github.com/miekg/dns v1.1.68 // indirect
	github.com/sirupsen/logrus v1.9.4 // indirect
	github.com/vishvananda/netns v0.0.5 // indirect
	go.uber.org/multierr v1.10.0 // indirect
	go.uber.org/zap v1.27.1 // indirect
	go.yaml.in/yaml/v3 v3.0.6 // indirect
	golang.org/x/mod v0.24.0 // indirect
	golang.org/x/net v0.43.0 // indirect
	golang.org/x/sync v0.14.0 // indirect
	golang.org/x/sys v0.49.0 // indirect
	golang.org/x/tools v0.33.0 // indirect
)

replace github.com/iniwex5/quectel-qmi-go => ./third_party/quectel-qmi-go
