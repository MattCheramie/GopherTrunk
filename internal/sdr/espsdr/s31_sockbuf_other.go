//go:build !unix

package espsdr

import "net"

// recvBufferBytes is 0 where the granted buffer cannot be read.
func recvBufferBytes(*net.UDPConn) int { return 0 }
