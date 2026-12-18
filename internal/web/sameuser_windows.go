package web

import (
	"encoding/binary"
	"errors"
	"fmt"
	"net/netip"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

// platformUsers: the owner of a TCP socket is the owning process in
// GetExtendedTcpTable, and its user is the SID of the process token.
func platformUsers() (peer func(local, remote netip.AddrPort) (string, error), self func() (string, error)) {
	return tcpUser, func() (string, error) { return tokenUser(windows.GetCurrentProcessToken()) }
}

var procGetExtendedTcpTable = windows.NewLazySystemDLL("iphlpapi.dll").NewProc("GetExtendedTcpTable")

const (
	afInet                = 2 // AF_INET
	tcpTableOwnerPIDAll   = 5 // TCP_TABLE_OWNER_PID_ALL
	errInsufficientBuffer = 122
	stateTimeWait         = 11 // MIB_TCP_STATE_TIME_WAIT
	rowSize               = 24 // MIB_TCPROW_OWNER_PID: state, laddr, lport, raddr, rport, pid
)

// tcpTable returns MIB_TCPTABLE_OWNER_PID (IPv4): a count, then the rows.
func tcpTable() ([]byte, error) {
	var size uint32
	for range 8 { // the table may grow between the two calls
		var buf []byte
		var p unsafe.Pointer
		if size > 0 {
			buf = make([]byte, size)
			p = unsafe.Pointer(&buf[0])
		}
		r, _, _ := procGetExtendedTcpTable.Call(uintptr(p), uintptr(unsafe.Pointer(&size)), 0, afInet, tcpTableOwnerPIDAll, 0)
		switch syscall.Errno(r) {
		case 0:
			return buf[:size], nil
		case errInsufficientBuffer:
		default:
			return nil, fmt.Errorf("GetExtendedTcpTable: %w", syscall.Errno(r))
		}
	}
	return nil, errors.New("GetExtendedTcpTable: a tabela não parou de crescer")
}

// tcpUser returns the user of the process that owns the socket at remote
// talking to local. Only IPv4: the server listens on 127.0.0.1.
func tcpUser(local, remote netip.AddrPort) (string, error) {
	tab, err := tcpTable()
	if err != nil {
		return "", err
	}
	if len(tab) < 4 {
		return "", errors.New("tabela TCP vazia")
	}
	n := int(binary.LittleEndian.Uint32(tab))
	endpoint := func(addr []byte, port []byte) netip.AddrPort { // network byte order, port in the low 16 bits
		return netip.AddrPortFrom(netip.AddrFrom4([4]byte(addr)), binary.BigEndian.Uint16(port))
	}
	for i := 0; i < n && 4+(i+1)*rowSize <= len(tab); i++ {
		row := tab[4+i*rowSize : 4+(i+1)*rowSize]
		if endpoint(row[4:8], row[8:10]) != remote || endpoint(row[12:16], row[16:18]) != local {
			continue
		}
		pid := binary.LittleEndian.Uint32(row[20:24])
		if binary.LittleEndian.Uint32(row[0:4]) == stateTimeWait || pid == 0 {
			return "", errors.New("o socket não tem processo dono (TIME_WAIT)")
		}
		return processUser(pid)
	}
	return "", errors.New("socket do outro lado não encontrado na tabela TCP")
}

func processUser(pid uint32) (string, error) {
	h, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, pid)
	if err != nil {
		return "", fmt.Errorf("OpenProcess %d: %w", pid, err)
	}
	defer windows.CloseHandle(h)
	var tok windows.Token
	if err := windows.OpenProcessToken(h, windows.TOKEN_QUERY, &tok); err != nil {
		return "", fmt.Errorf("OpenProcessToken %d: %w", pid, err)
	}
	defer tok.Close()
	return tokenUser(tok)
}

func tokenUser(tok windows.Token) (string, error) {
	u, err := tok.GetTokenUser()
	if err != nil {
		return "", err
	}
	return u.User.Sid.String(), nil
}
