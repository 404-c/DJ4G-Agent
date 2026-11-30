// airsim-mu300d 独立入口（保留给旧部署/上游对照）。
// 集成版 cmd/airsim-integrated 直接复用 internal/gatewayd。
package main

import (
	"os"

	"airsim.local/dj4g/internal/gatewayd"
)

func main() {
	gatewayd.Run(os.Args[1:])
}
