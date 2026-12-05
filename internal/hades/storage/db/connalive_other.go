//go:build !unix

package db

import "net"

// connAlive has no cheap check here. pgxpool's idle ping still runs.
func connAlive(net.Conn) bool { return true }
