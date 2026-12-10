//go:build !linux

package server

import "net"

// loopbackPeerUID is only implemented on Linux. Elsewhere the same-user check stays off and a
// token is the way to keep other accounts out.
func loopbackPeerUID(remote, local *net.TCPAddr) (int, bool) { return 0, false }
