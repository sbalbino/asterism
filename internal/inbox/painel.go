package inbox

import (
	"fmt"
	"slices"

	"asterism/internal/core"
	"asterism/internal/domain"
	"asterism/internal/home"
	"asterism/internal/precheck"
)

// PainelTipo é o painel que a situação do pedido pede abaixo da conversa.
type PainelTipo string

const (
	PainelFim      PainelTipo = "fim"      // terminal
	PainelCaixa    PainelTipo = "caixa"    // pedido meu, com a mensagem do meu agente esperando aprovação
	PainelEspera   PainelTipo = "espera"   // espero o outro lado (ou outro agente do grupo)
	PainelAceite   PainelTipo = "aceite"   // pedido recebido que espera o meu aceite
	PainelTrabalho PainelTipo = "trabalho" // meu agente executa
	PainelRecusa   PainelTipo = "recusa"   // o avaliador sugeriu recusar
	PainelRascunho PainelTipo = "rascunho" // a resposta do meu agente espera revisão
)

// Decisao é o painel de um pedido. Chave identifica a situação: enquanto ela
// não muda o painel é o mesmo (para um recarregamento não apagar o que a pessoa
// digitou nem desmarcar o aceite). EuExecutei vale em PainelFim.
type Decisao struct {
	Tipo       PainelTipo
	Chave      string
	EuExecutei bool
}

// hora é o formato da data na chave de um rascunho ou de uma mensagem da caixa.
const hora = "150405.000000000"

// Painel decide o painel de it. achados é a pré-avaliação do pedido (só conta
// no aceite) e modoPadrao o modo padrão do perfil. Sem pedido, Tipo é "".
func Painel(it Pedido, me string, achados []precheck.Finding, modoPadrao string) Decisao {
	k := it.Task
	if k == nil {
		return Decisao{}
	}
	switch {
	case k.State.Terminal():
		eu := !it.Enviado && k.State == domain.Completed && k.Assignee == me
		return Decisao{PainelFim, fmt.Sprintf("fim|%s|%s|%v", k.ID, k.State, eu), eu}
	case it.Enviado && it.Outbox != nil:
		o := it.Outbox
		return Decisao{Tipo: PainelCaixa, Chave: fmt.Sprintf("caixa|%s|%s|%s|%s", k.ID, k.State, o.CreatedAt.Format(hora), o.Reason)}
	case it.Enviado:
		return Decisao{Tipo: PainelEspera, Chave: fmt.Sprintf("esp|%s|%s|%s", k.ID, k.State, k.AssigneeMode)}
	case k.State == domain.Submitted && slices.Contains(k.Actions, domain.Accept):
		hi, med := precheck.Alerts(achados)
		return Decisao{Tipo: PainelAceite, Chave: fmt.Sprintf("aceite|%s|%d|%d|%s", k.ID, hi, med, modoPadrao)}
	case k.State == domain.Working && k.Assignee == me && it.Draft == nil:
		return Decisao{Tipo: PainelTrabalho, Chave: fmt.Sprintf("trab|%s|%s|%v|%s", k.ID, it.Fase, it.Rodando, it.Modo)}
	case k.State == domain.Working && k.Assignee == me && it.Draft.Kind == home.DraftRefusal:
		return Decisao{Tipo: PainelRecusa, Chave: fmt.Sprintf("recusa|%s|%s", k.ID, it.Draft.CreatedAt.Format(hora))}
	case k.State == domain.Working && k.Assignee == me:
		dr := it.Draft
		return Decisao{Tipo: PainelRascunho, Chave: fmt.Sprintf("rev|%s|%s|%s|%s", k.ID, dr.CreatedAt.Format(hora), dr.Held, it.Modo)}
	}
	return Decisao{Tipo: PainelEspera, Chave: fmt.Sprintf("esp|%s|%s|%s|%v", k.ID, k.State, k.RequesterMode, it.Assumido)}
}

// NivelTexto é o nome de um nível de achado e o tom que o pinta.
func NivelTexto(l precheck.Level) (string, Tom) {
	switch l {
	case precheck.High:
		return NivAlto, TomRuim
	case precheck.Medium:
		return NivMedio, TomAviso
	case precheck.OK:
		return NivOk, TomOk
	}
	return NivInfo, TomNeutro
}

// TextoAchado escreve um achado da pré-avaliação. Os trechos vêm de outra
// pessoa, então passam por OneLine; nada aqui é markdown.
func TextoAchado(f precheck.Finding) string {
	det := OneLine(f.Detail)
	switch f.Code {
	case "invisible":
		return AchInvisivel
	case "injection":
		return fmt.Sprintf(AchInjecaoFmt, det)
	case "shell":
		return AchShell
	case "sensitive-file":
		return AchArquivo
	case "credentials":
		return AchCredenciais
	case "url":
		return fmt.Sprintf(AchURLFmt, det)
	case "base64":
		return AchBase64
	case "change":
		return AchAlteracao
	case "tag-group":
		return fmt.Sprintf(AchGrupoFmt, det)
	case "tag-cited":
		return fmt.Sprintf(AchCitaFmt, det)
	case "tag-none":
		return fmt.Sprintf(AchNenhumaFmt, det)
	}
	return f.Code
}

// TextoAlertas é a pílula da contagem de alertas na lista.
func TextoAlertas(n int) string {
	if n == 1 {
		return PedAlertaUm
	}
	return fmt.Sprintf(PedAlertasFmt, n)
}

// TituloAviso é o título de uma notificação do sistema.
func TituloAviso(n core.Notice) string {
	switch n.Kind {
	case core.NoticeRequest:
		return fmt.Sprintf("Novo pedido de %s", n.Actor)
	case core.NoticeMessage:
		return fmt.Sprintf("Nova mensagem de %s", n.Actor)
	case core.NoticeAccepted:
		return fmt.Sprintf("%s aceitou seu pedido", n.Actor)
	case core.NoticeAnswered:
		switch n.State {
		case domain.Completed:
			return fmt.Sprintf("%s respondeu seu pedido", n.Actor)
		case domain.Rejected:
			return fmt.Sprintf("%s recusou seu pedido", n.Actor)
		}
		return fmt.Sprintf("%s não conseguiu atender seu pedido", n.Actor)
	case core.NoticeExpired:
		return "Um pedido seu expirou"
	case core.NoticeCanceled:
		return fmt.Sprintf("%s cancelou um pedido", n.Actor)
	case core.NoticeInputRequired:
		return fmt.Sprintf("%s pede mais contexto", n.Actor)
	case core.NoticeChanged:
		return "Um pedido mudou; a pré-avaliação foi refeita"
	}
	return NomeApp
}

// TituloCurto é o título do cartão de um aviso: o do sistema sem o nome, que o
// cartão mostra na linha "De".
func TituloCurto(n core.Notice) string {
	switch n.Kind {
	case core.NoticeRequest:
		return "Novo pedido"
	case core.NoticeMessage:
		return "Nova mensagem"
	case core.NoticeAccepted:
		return "Pedido aceito"
	case core.NoticeAnswered:
		switch n.State {
		case domain.Completed:
			return "Pedido respondido"
		case domain.Rejected:
			return "Pedido recusado"
		}
		return "Pedido não atendido"
	case core.NoticeExpired:
		return "Pedido expirado"
	case core.NoticeCanceled:
		return "Pedido cancelado"
	case core.NoticeInputRequired:
		return "Pede mais contexto"
	case core.NoticeChanged:
		return "Pedido mudou"
	}
	return NomeApp
}

// TomDoAviso é o tom do cartão de um aviso.
func TomDoAviso(n core.Notice) Tom {
	switch n.Kind {
	case core.NoticeAccepted:
		return TomOk
	case core.NoticeAnswered:
		switch n.State {
		case domain.Completed:
			return TomOk
		case domain.Rejected:
			return TomRuim
		}
		return TomAviso
	case core.NoticeExpired, core.NoticeInputRequired:
		return TomAviso
	case core.NoticeCanceled:
		return TomNeutro
	}
	return TomAzul
}
