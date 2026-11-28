//go:build !linux

package cloudagent

import "net"

func configurePushDialer(_ *net.Dialer) {}
