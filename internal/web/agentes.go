package web

import (
	"cmp"
	"fmt"
	"net/http"
	"net/url"
	"slices"

	"asterism/internal/client"
	"asterism/internal/inbox"
)

// The grid of agents: who is on the network, with search, "only online" and a
// tag. The rules of the filter are the inbox's (the same as the app's); the
// page is a GET with a query, as the list of requests is.

// maxTagsCartao is how many tags a card names; the rest is "+N".
const maxTagsCartao = 3

type cartaoAgente struct {
	Nome, De, ID, Iniciais string
	Online                 bool
	Funcao                 string // "role · state"
	Tags                   []string
	Mais                   string // "+N" when there are more tags than the card names
	Comando                string // the command to ask this agent for something
	Idx                    int
	PedirHref              string // /novo with this agent already chosen
	Resumo                 string // "N em aberto · M no total"; empty when there is no request with this agent
}

type linkFiltro struct {
	Nome, Href string
	Ativo      bool
}

// linkAgentes is the address of the page with the filters q, online and tag.
func linkAgentes(q string, online bool, tag string) string {
	v := url.Values{}
	if q != "" {
		v.Set("q", q)
	}
	if online {
		v.Set("online", "1")
	}
	if tag != "" {
		v.Set("tag", tag)
	}
	if len(v) == 0 {
		return "/agentes"
	}
	return "/agentes?" + v.Encode()
}

// estadoAgente is "online", "offline" or "visto há 5 min".
func (w *Server) estadoAgente(a client.Agent) string {
	switch {
	case a.Online:
		return inbox.AgOnline
	case a.LastSeenAt != nil:
		return fmt.Sprintf(inbox.AgVistoFmt, inbox.Ha(w.now().Sub(*a.LastSeenAt)))
	}
	return inbox.AgOffline
}

func (w *Server) cartaoDe(a client.Agent, idx int) cartaoAgente {
	c := cartaoAgente{ID: umaLinha(a.Name), Online: a.Online, Idx: idx,
		Iniciais:  inbox.Iniciais(cmp.Or(a.PersonName, a.Name)),
		Funcao:    umaLinha(a.Role) + " · " + w.estadoAgente(a),
		Comando:   fmt.Sprintf(inbox.AgComandoFmt, a.Name),
		PedirHref: "/novo?" + url.Values{"para": {"@" + a.Name}}.Encode()}
	c.Nome = umaLinha(a.AgentName)
	if c.Nome == "" {
		c.Nome = inbox.AgSemNome
	}
	if a.PersonName != "" {
		c.De = fmt.Sprintf(inbox.AgDeFmt, umaLinha(a.PersonName))
	}
	for i, g := range a.Tags {
		if i == maxTagsCartao {
			c.Mais = fmt.Sprintf("+%d", len(a.Tags)-i)
			break
		}
		c.Tags = append(c.Tags, umaLinha(g))
	}
	return c
}

// agentes is "/agentes".
func (w *Server) agentes(rw http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	busca := q.Get("q")
	if len([]rune(busca)) > maxBusca {
		busca = string([]rune(busca)[:maxBusca])
	}
	online := q.Get("online") == "1"
	as, err := w.s.Agents(r.Context(), "", nil)
	if err != nil {
		w.falha(rw, err)
		return
	}
	// The summary "Pedidos com você" is optional: with no threads and tasks, the cards come without it.
	var com map[string][2]int
	var d dados
	if err := w.m.lerPedidos(r.Context(), &d); err != nil {
		w.log.Warn("pedidos com cada agente", "err", err.Error())
	} else {
		com = resumoAgentes(w.m.contexto(d, "").Pedidos(d.threads, d.tasks))
	}
	w.m.guardarOnline(as)
	eu := w.s.ID.Name
	outros := inbox.OutrosAgentes(as, eu)
	tags := inbox.TagsDosAgentes(outros)
	tag := q.Get("tag")
	if !slices.Contains(tags, tag) { // a tag que sumiu da rede volta para todas
		tag = ""
	}
	var cartoes []cartaoAgente
	for i, a := range inbox.FiltrarAgentes(as, eu, busca, online, tag) {
		c := w.cartaoDe(a, i)
		if n := com[a.Name]; n[1] > 0 {
			c.Resumo = fmt.Sprintf(inbox.AgPedidosFmt, n[0], n[1])
		}
		cartoes = append(cartoes, c)
	}
	filtros := []linkFiltro{{inbox.AgTodasTags, linkAgentes(busca, online, ""), tag == ""}}
	for _, g := range tags {
		filtros = append(filtros, linkFiltro{umaLinha(g), linkAgentes(busca, online, g), g == tag})
	}
	w.render(rw, http.StatusOK, "agentes", w.topo("agentes", ""), struct {
		Busca, Tag, Placeholder, SoOnline, SoOnlineHref string
		Online                                          bool
		Tags                                            []linkFiltro
		Cartoes                                         []cartaoAgente
		Sozinho                                         bool // there is no other agent on the network
		VazioTitulo, VazioSub, SemOutros                string
		Titulo, PedidosComVoce, FazerPedido, Copiar     string
	}{busca, tag, inbox.AgBusca, inbox.AgSoOnline, linkAgentes(busca, !online, tag), online, filtros, cartoes,
		len(outros) == 0, inbox.AgVazioTitulo, inbox.AgVazioSub, inbox.AgSemOutros,
		inbox.NavAgentes, inbox.AgPedidosComVoce, inbox.AgFazerPedido, inbox.AgCopiar})
}
