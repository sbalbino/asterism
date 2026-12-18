package web

import (
	"bufio"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net/netip"
	"os"
	"strconv"
	"strings"
)

// platformUsers: the owner of a TCP socket is the uid column of /proc/net/tcp
// and /proc/net/tcp6, in the row of the client's own socket.
func platformUsers() (peer func(local, remote netip.AddrPort) (string, error), self func() (string, error)) {
	return procUser, func() (string, error) { return strconv.Itoa(os.Geteuid()), nil }
}

var errSemSocket = errors.New("socket do outro lado não encontrado em /proc/net/tcp")

// procUser returns the uid that owns the socket at remote talking to local
// (the addresses of the connection as the server sees them).
func procUser(local, remote netip.AddrPort) (string, error) {
	local = netip.AddrPortFrom(local.Addr().Unmap(), local.Port())
	remote = netip.AddrPortFrom(remote.Addr().Unmap(), remote.Port())
	for _, name := range []string{"/proc/net/tcp", "/proc/net/tcp6"} {
		f, err := os.Open(name)
		if errors.Is(err, os.ErrNotExist) { // tcp6 without IPv6
			continue
		}
		if err != nil {
			return "", err
		}
		uid, err := uidInTable(f, remote, local)
		f.Close()
		if !errors.Is(err, errSemSocket) {
			return uid, err
		}
	}
	return "", errSemSocket
}

// uidInTable finds the row of the socket with local address from and remote
// address to and returns its uid. Columns: sl local rem st tx:rx tr:tm retrnsmt uid ...
func uidInTable(r io.Reader, from, to netip.AddrPort) (string, error) {
	sc := bufio.NewScanner(r)
	sc.Scan() // header
	for sc.Scan() {
		f := strings.Fields(sc.Text())
		if len(f) < 8 {
			continue
		}
		la, err1 := parseProcAddr(f[1])
		ra, err2 := parseProcAddr(f[2])
		if err1 != nil || err2 != nil || la != from || ra != to {
			continue
		}
		// TIME_WAIT (06) shows a fixed uid 0, never the owner. A request socket
		// (not yet accepted) is printed as SYN_RECV (03) with the uid of the
		// listener, which is what open wants when it checks the server side.
		// 0C is refused too, defensively, though the kernel does not print it.
		switch f[3] {
		case "06", "0C":
			return "", fmt.Errorf("o socket está no estado %s e o /proc não diz o dono", f[3])
		}
		return f[7], nil
	}
	return "", errors.Join(errSemSocket, sc.Err())
}

// parseProcAddr reads "0100007F:6B4F" (IPv4) or the 32-digit IPv6 form: the
// address in 32-bit words in host byte order, then the port in hex.
func parseProcAddr(s string) (netip.AddrPort, error) {
	host, port, ok := strings.Cut(s, ":")
	p, err := strconv.ParseUint(port, 16, 16)
	if !ok || err != nil || (len(host) != 8 && len(host) != 32) {
		return netip.AddrPort{}, errors.New("endereço inválido")
	}
	var b [16]byte
	for i := 0; i < len(host)/8; i++ {
		w, err := strconv.ParseUint(host[i*8:i*8+8], 16, 32)
		if err != nil {
			return netip.AddrPort{}, err
		}
		binary.NativeEndian.PutUint32(b[i*4:], uint32(w))
	}
	a := netip.AddrFrom16(b)
	if len(host) == 8 {
		a = netip.AddrFrom4([4]byte(b[:4]))
	}
	return netip.AddrPortFrom(a.Unmap(), uint16(p)), nil
}
