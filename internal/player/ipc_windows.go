//go:build windows

package player

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"net"
	"os"

	"github.com/Microsoft/go-winio"
)

func allocateIPCPath() (string, error) {
	var b [4]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return fmt.Sprintf(`\\.\pipe\mt-%d-%s`, os.Getpid(), hex.EncodeToString(b[:])), nil
}

func dialIPC(ctx context.Context, pipePath string) (net.Conn, error) {
	return winio.DialPipeContext(ctx, pipePath)
}

func cleanupIPC(string) {}
