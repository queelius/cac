//go:build linux

package server

import (
	"bufio"
	"encoding/binary"
	"encoding/hex"
	"net"
	"os"
	"strconv"
	"strings"
)

// loopbackPeerUID returns the uid of the local account that owns the other end of a loopback
// TCP connection. remote is the peer's address as we see it, local is our own end.
//
// The kernel lists every TCP socket of this network namespace in /proc/net/tcp and tcp6, with
// the owning uid. The peer's socket is the row whose local address is our remote address and
// whose remote address is our local address.
func loopbackPeerUID(remote, local *net.TCPAddr) (int, bool) {
	for _, f := range []string{"/proc/net/tcp", "/proc/net/tcp6"} {
		if uid, ok := scanProcNetTCP(f, remote, local); ok {
			return uid, true
		}
	}
	return 0, false
}

func scanProcNetTCP(path string, remote, local *net.TCPAddr) (int, bool) {
	fh, err := os.Open(path)
	if err != nil {
		return 0, false
	}
	defer fh.Close()
	sc := bufio.NewScanner(fh)
	sc.Scan() // header
	for sc.Scan() {
		f := strings.Fields(sc.Text())
		if len(f) < 8 {
			continue
		}
		if !procAddrEquals(f[1], remote) || !procAddrEquals(f[2], local) {
			continue
		}
		uid, err := strconv.Atoi(f[7])
		if err != nil {
			return 0, false
		}
		return uid, true
	}
	return 0, false
}

// procAddrEquals compares a "HEXADDR:HEXPORT" column with addr. The address is printed as
// 32-bit words in host byte order, so each 4-byte group is reversed on little-endian machines.
func procAddrEquals(col string, addr *net.TCPAddr) bool {
	hexAddr, hexPort, ok := strings.Cut(col, ":")
	if !ok {
		return false
	}
	port, err := strconv.ParseUint(hexPort, 16, 16)
	if err != nil || int(port) != addr.Port {
		return false
	}
	raw, err := hex.DecodeString(hexAddr)
	if err != nil || (len(raw) != 4 && len(raw) != 16) {
		return false
	}
	if nativeLittleEndian {
		for i := 0; i+4 <= len(raw); i += 4 {
			raw[i], raw[i+1], raw[i+2], raw[i+3] = raw[i+3], raw[i+2], raw[i+1], raw[i]
		}
	}
	return net.IP(raw).Equal(addr.IP)
}

// 127.0.0.1 is printed as 0100007F on little-endian kernels and 7F000001 on big-endian ones.
var nativeLittleEndian = binary.NativeEndian.Uint16([]byte{1, 0}) == 1
