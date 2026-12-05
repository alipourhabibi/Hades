//go:build unix

package db

import (
	"crypto/tls"
	"errors"
	"net"
	"syscall"
)

// connAlive peeks at an idle connection without waiting. A live one has
// nothing to read. A connection the server closed has its last message or
// EOF waiting. MSG_PEEK leaves the bytes where they are, and the cost is one
// system call.
//
// A read deadline does not work here: Go checks a deadline that has passed
// before it reads, so a very short one never looks at the socket.
func connAlive(nc net.Conn) bool {
	if t, ok := nc.(*tls.Conn); ok {
		nc = t.NetConn()
	}
	sc, ok := nc.(syscall.Conn)
	if !ok {
		return true
	}
	raw, err := sc.SyscallConn()
	if err != nil {
		return false
	}
	alive := false
	err = raw.Read(func(fd uintptr) bool {
		var b [1]byte
		n, _, rerr := syscall.Recvfrom(int(fd), b[:], syscall.MSG_PEEK|syscall.MSG_DONTWAIT)
		// Nothing waiting is the only healthy answer for an idle connection.
		// Data (n > 0), EOF (n == 0) or another error all mean drop it.
		alive = n < 0 && (errors.Is(rerr, syscall.EAGAIN) || errors.Is(rerr, syscall.EWOULDBLOCK))
		return true
	})
	return err == nil && alive
}
