//go:build !windows

package player

import "net"

func listenMockIPC(ipcPath string) (net.Listener, error) {
	return net.Listen("unix", ipcPath)
}
