package inbox

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/url"
	"syscall"

	"asterism/internal/client"
)

// ErroRede traduz um erro de rede em uma frase em pt-BR. addr é o "host:porta"
// do servidor ("" quando não se sabe). detalhe é o texto técnico, só para o erro
// que não tem uma causa conhecida (TLS e afins). ok é false quando err não é de
// rede, ou é a troca da impressão digital (que tem texto próprio): quem chama
// mostra o erro como veio.
func ErroRede(err error, addr string) (frase, detalhe string, ok bool) {
	if err == nil || errors.Is(err, client.ErrFingerprintChanged) {
		return "", "", false
	}
	var (
		dns *net.DNSError
		ue  *url.Error
		ne  net.Error
	)
	isDNS := errors.As(err, &dns)
	if !isDNS && !errors.As(err, &ue) && !errors.As(err, &ne) && !errors.Is(err, context.DeadlineExceeded) {
		return "", "", false
	}
	host := addr
	if h, _, e := net.SplitHostPort(addr); e == nil {
		host = h
	}
	if addr == "" {
		addr, host = ErroRedeServidor, ErroRedeServidor
	}
	switch {
	case isDNS:
		return fmt.Sprintf(ErroRedeDNS, host), "", true
	case recusada(err):
		return fmt.Sprintf(ErroRedeRecusou, addr), "", true
	case errors.Is(err, context.DeadlineExceeded), errors.Is(err, syscall.ENETUNREACH), errors.Is(err, syscall.EHOSTUNREACH),
		errors.As(err, &ne) && ne.Timeout():
		return fmt.Sprintf(ErroRedeConectar, addr), "", true
	}
	// O detalhe é só o erro de dentro: o url.Error acrescenta verbo e URL.
	detalhe = err.Error()
	if ue != nil && ue.Err != nil {
		detalhe = ue.Err.Error()
	}
	return fmt.Sprintf(ErroRedeFalhou, addr), detalhe, true
}

// wsaeconnrefused é o WSAECONNREFUSED do Winsock: no Windows o errno da recusa
// não é o syscall.ECONNREFUSED. Em outros sistemas o valor não ocorre.
const wsaeconnrefused = syscall.Errno(10061)

// recusada diz se err é uma conexão recusada pelo servidor.
func recusada(err error) bool {
	var errno syscall.Errno
	return errors.Is(err, syscall.ECONNREFUSED) || errors.As(err, &errno) && errno == wsaeconnrefused
}
