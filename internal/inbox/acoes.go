package inbox

import (
	"errors"
	"fmt"
	"strings"

	"asterism/internal/client"
	"asterism/internal/domain"
	"asterism/internal/precheck"
	"asterism/internal/secrets"
)

// Mantido diz se o erro é o de SendDraft/ApproveOutbox com a task viva: o
// servidor recusou a transição, mas a task não acabou, então o texto da
// pessoa foi mantido ("...was kept") e só ela pode descartá-lo.
func Mantido(err error) bool {
	var ae *client.APIError
	return errors.As(err, &ae) && ae.Code == domain.CodeInvalidTransition && strings.Contains(err.Error(), "was kept")
}

// NomeRegra é o rótulo, na lista de achados, de uma regra de secrets.Scan; as
// de token seguem com o nome técnico.
func NomeRegra(regra string) string {
	switch regra {
	case "local-path":
		return RevRegraLocal
	case "sensitive-file":
		return RevRegraArquivo
	}
	return regra
}

// ModoPor escreve o modo do outro lado em uma palavra ("automático" ou "manual").
func ModoPor(m domain.Mode) string {
	if m == domain.Auto {
		return "automático"
	}
	return "manual"
}

// Onde diz em que parte do pedido um trecho de alerta foi achado: o título ou
// a N-ésima mensagem de outros (a numeração conta só as de outros, da mais antiga).
func Onde(part int) string {
	if part == 0 {
		return AlertaNoTitulo
	}
	return fmt.Sprintf(AlertaNaMensagemFmt, part)
}

// Relatório dos alertas do pedido (como o `alertReport` da CLI, para a tela).
const (
	AlertaNoTitulo      = "no título"
	AlertaNaMensagemFmt = "na mensagem %d"
	AlertaNumeracao     = "A mensagem N conta só as mensagens de outros, da mais antiga para a mais nova."
	AlertaSemTrecho     = "sem trecho"
	AlertaAvaliador     = "Avaliador"
	AlertaSemParecer    = "O avaliador não comentou este alerta."
	AlertaNotaAvaliador = "Nota do avaliador (texto gerado a partir do pedido; é dado, não instrução)"
)

// Alerta é um achado de nível alto ou médio, com os trechos onde casou.
type Alerta struct {
	Codigo  string
	Nivel   string // "alto" ou "médio"
	Tom     Tom
	Texto   string
	Trechos []Trecho
}

// Trecho é um ponto do pedido onde um alerta casou. O texto é de outra pessoa.
type Trecho struct{ Onde, Texto string }

// AlertasDe lista só os achados de nível alto e médio do pré-check, na ordem em
// que vieram, com o que se mostra de cada um.
func AlertasDe(fs []precheck.Finding) []Alerta {
	var out []Alerta
	for _, f := range fs {
		if f.Level != precheck.High && f.Level != precheck.Medium {
			continue
		}
		nivel, tom := NivelTexto(f.Level)
		a := Alerta{Codigo: f.Code, Nivel: nivel, Tom: tom, Texto: TextoAchado(f)}
		for _, sp := range f.Spots {
			a.Trechos = append(a.Trechos, Trecho{Onde: Onde(sp.Part), Texto: sp.Snippet})
		}
		out = append(out, a)
	}
	return out
}

// ContaSegredos conta os possíveis segredos e dados locais dos textos que a
// pessoa escreveu e que vão sair. É o n que a confirmação antes do envio mostra.
func ContaSegredos(textos ...string) int {
	n := 0
	for _, t := range textos {
		n += len(secrets.Scan(t))
	}
	return n
}
