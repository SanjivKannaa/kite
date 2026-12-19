//go:build windows

package main

import (
	"context"
	"net"
	"syscall"

	"golang.org/x/sys/windows"
)

func broadcastConn() (net.PacketConn, error) {
	lc := net.ListenConfig{Control: func(_, _ string, c syscall.RawConn) error {
		var serr error
		c.Control(func(fd uintptr) {
			serr = windows.SetsockoptInt(windows.Handle(fd), windows.SOL_SOCKET, windows.SO_BROADCAST, 1)
		})
		return serr
	}}
	return lc.ListenPacket(context.Background(), "udp4", ":0")
}
