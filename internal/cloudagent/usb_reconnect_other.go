//go:build !linux

package cloudagent

import "log"

func startUSBLinkMonitor(agent *agent, logger *log.Logger) {}
