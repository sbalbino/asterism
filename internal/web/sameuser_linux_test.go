package web

import (
	"encoding/binary"
	"fmt"
	"net"
	"net/netip"
	"os"
	"strconv"
	"strings"
	"testing"
)

// TestProcUserReal: a conexão deste mesmo teste é reconhecida como do mesmo
// uid, pela tabela real do kernel.
func TestProcUserReal(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	cli, err := net.Dial("tcp", ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer cli.Close()
	srv, err := ln.Accept()
	if err != nil {
		t.Fatal(err)
	}
	defer srv.Close()
	local, remote := srv.LocalAddr().(*net.TCPAddr).AddrPort(), srv.RemoteAddr().(*net.TCPAddr).AddrPort()
	peer, self := platformUsers()
	if peer == nil || self == nil {
		t.Fatal("o Linux tem de ter o lookup")
	}
	want, err := self()
	if err != nil || want != strconv.Itoa(os.Geteuid()) {
		t.Fatalf("self = %q %v", want, err)
	}
	got, err := peer(local, remote)
	if err != nil || got != want {
		t.Fatalf("uid do outro lado = %q (%v), quer %q", got, err, want)
	}
	// e uma conexão que não existe não é reconhecida: é erro, não "mesmo usuário"
	if got, err := peer(local, netip.MustParseAddrPort("127.0.0.1:1")); err == nil {
		t.Errorf("socket inexistente deu uid %q", got)
	}
	// o Server inteiro, sem injeção, aceita o cliente do próprio teste
	f := newFixture(t)
	if f.w.peerUser == nil {
		t.Fatal("o Server do Linux nasce sem checagem")
	}
	f.login("/")
	if r := f.get("/"); r.Status != 200 {
		t.Errorf("/ = %d", r.Status)
	}
}

// procAddr writes an address as /proc/net/tcp{,6} does: 32-bit words in host
// byte order in hex, then the port.
func procAddr(ap netip.AddrPort) string {
	var b []byte
	if ap.Addr().Is4() {
		a := ap.Addr().As4()
		b = a[:]
	} else {
		a := ap.Addr().As16()
		b = a[:]
	}
	var sb strings.Builder
	for i := 0; i < len(b); i += 4 {
		fmt.Fprintf(&sb, "%08X", binary.NativeEndian.Uint32(b[i:]))
	}
	return fmt.Sprintf("%s:%04X", sb.String(), ap.Port())
}

func procLine(n int, from, to netip.AddrPort, state, uid string) string {
	return fmt.Sprintf("%4d: %s %s %s 00000000:00000000 00:00000000 00000000 %5s        0 %d 1 0000000000000000 100 0 0 10 0\n",
		n, procAddr(from), procAddr(to), state, uid, 4000+n)
}

const procHeader = "  sl  local_address rem_address   st tx_queue rx_queue tr tm->when retrnsmt   uid  timeout inode\n"

func TestUidInTable(t *testing.T) {
	srv := netip.MustParseAddrPort("127.0.0.1:27471")
	cli := netip.MustParseAddrPort("127.0.0.1:40000")
	v6srv := netip.MustParseAddrPort("[::1]:27471")
	v6cli := netip.MustParseAddrPort("[::1]:40000")
	lookup := func(table string, from, to netip.AddrPort) (string, error) {
		return uidInTable(strings.NewReader(table), from, to)
	}
	// a linha do cliente é a que tem o endereço dele como local; a do servidor (dono: 1000) não conta
	tab := procHeader +
		procLine(1, srv, cli, "01", "1000") +
		procLine(2, netip.MustParseAddrPort("127.0.0.1:40001"), srv, "01", "1002") +
		procLine(3, cli, srv, "01", "1001")
	if uid, err := lookup(tab, cli, srv); err != nil || uid != "1001" {
		t.Errorf("cliente = %q %v", uid, err)
	}
	if uid, err := lookup(tab, srv, cli); err != nil || uid != "1000" {
		t.Errorf("servidor = %q %v", uid, err)
	}
	if _, err := lookup(tab, netip.MustParseAddrPort("127.0.0.1:40002"), srv); err == nil {
		t.Error("socket que não está na tabela")
	}
	// IPv6, e IPv4 mapeado em IPv6 é o mesmo endereço
	tab6 := procHeader + procLine(0, v6cli, v6srv, "01", "1003")
	if uid, err := lookup(tab6, v6cli, v6srv); err != nil || uid != "1003" {
		t.Errorf("tcp6 = %q %v", uid, err)
	}
	mapped := netip.AddrPortFrom(netip.AddrFrom16(cli.Addr().As16()), cli.Port())
	mappedSrv := netip.AddrPortFrom(netip.AddrFrom16(srv.Addr().As16()), srv.Port())
	if uid, err := lookup(procHeader+procLine(0, mapped, mappedSrv, "01", "1004"), cli, srv); err != nil || uid != "1004" {
		t.Errorf("mapeado = %q %v", uid, err)
	}
	// TIME_WAIT (uid fixo 0) e NEW_SYN_RECV (uid do listener) não dizem o dono: recusa;
	// SYN_RECV e CLOSING são sockets completos, com o uid deles
	if uid, err := lookup(procHeader+procLine(0, cli, srv, "0B", "1005"), cli, srv); err != nil || uid != "1005" {
		t.Errorf("CLOSING = %q %v", uid, err)
	}
	if uid, err := lookup(procHeader+procLine(0, cli, srv, "03", "1006"), cli, srv); err != nil || uid != "1006" {
		t.Errorf("SYN_RECV = %q %v", uid, err)
	}
	for _, st := range []string{"06", "0C"} {
		if uid, err := lookup(procHeader+procLine(0, cli, srv, st, "0"), cli, srv); err == nil {
			t.Errorf("estado %s deu uid %q", st, uid)
		}
	}
	// linhas quebradas e tabela vazia
	if _, err := lookup(procHeader+"lixo\n   1: ZZ:00 ZZ:00 01\n", cli, srv); err == nil {
		t.Error("tabela só com lixo")
	}
	if _, err := lookup("", cli, srv); err == nil {
		t.Error("tabela vazia")
	}
}

// TestParseProcAddr: um exemplo literal do kernel (x86 e arm64 são little-endian).
func TestParseProcAddr(t *testing.T) {
	if binary.NativeEndian.Uint16([]byte{1, 0}) != 1 {
		t.Skip("exemplo literal só vale em little-endian")
	}
	for in, want := range map[string]string{
		"0100007F:6B4F":                         "127.0.0.1:27471",
		"00000000000000000000000001000000:0050": "[::1]:80",
		"0000000000000000FFFF00000100007F:1F90": "127.0.0.1:8080",
	} {
		got, err := parseProcAddr(in)
		if err != nil || got.String() != want {
			t.Errorf("%s = %v %v, quer %s", in, got, err, want)
		}
	}
	for _, bad := range []string{"", "0100007F", "0100007F:ZZ", "01000:0050", "0100007F:10000"} {
		if _, err := parseProcAddr(bad); err == nil {
			t.Errorf("%q aceito", bad)
		}
	}
}
