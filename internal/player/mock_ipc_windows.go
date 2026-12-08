//go:build windows

package player

import (
	"net"

	"github.com/Microsoft/go-winio"
)

func listenMockIPC(ipcPath string) (net.Listener, error) {
	return winio.ListenPipe(ipcPath, nil)
}
