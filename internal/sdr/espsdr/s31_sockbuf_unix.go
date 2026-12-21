//go:build unix

package espsdr

import (
	"net"
	"syscall"
)

// recvBufferBytes is the receive buffer the system granted conn, as it
// reports it (Linux reports twice what it lets the data use); 0 when it
// cannot be read.
func recvBufferBytes(conn *net.UDPConn) int {
	raw, err := conn.SyscallConn()
	if err != nil {
		return 0
	}
	n := 0
	_ = raw.Control(func(fd uintptr) {
		v, err := syscall.GetsockoptInt(int(fd), syscall.SOL_SOCKET, syscall.SO_RCVBUF)
		if err == nil {
			n = v
		}
	})
	return n
}
