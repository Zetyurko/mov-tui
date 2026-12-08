//go:build !windows

package player

import (
	"context"
	"net"
	"os"
	"path/filepath"
)

const maxMacUSSockLen = 100

func allocateIPCPath() (string, error) {
	dir, err := os.MkdirTemp("", "mt")
	if err != nil {
		return "", err
	}
	sock := filepath.Join(dir, "s.sock")
	if len(sock) >= maxMacUSSockLen {
		_ = os.RemoveAll(dir)
		dir, err = os.MkdirTemp("/tmp", "mt")
		if err != nil {
			return "", err
		}
		sock = filepath.Join(dir, "s.sock")
	}
	_ = os.Chmod(dir, 0o700)
	return sock, nil
}

func dialIPC(ctx context.Context, sockPath string) (net.Conn, error) {
	return (&net.Dialer{}).DialContext(ctx, "unix", sockPath)
}

func cleanupIPC(sockPath string) {
	if sockPath == "" {
		return
	}
	_ = os.RemoveAll(filepath.Dir(sockPath))
}
