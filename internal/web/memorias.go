package web

import (
	"cmp"
	"fmt"
	"html/template"
	"net/http"
	"net/url"
	"slices"
	"strings"

	"asterism/internal/client"
	"asterism/internal/domain"
	"asterism/internal/inbox"
	"asterism/internal/mdsafe"
)

// The screen of the shared memory: the notes of the network. The list reads the
// notes (or the search of the server), the detail renders the body with mdsafe,
// and the writes are the person's own: only the author edits and retires, which
// the server also checks. A text that leaves passes through confirmarSegredo.

const (
	// maxNotasLista is how many notes the list reads; maxResultadosBusca how many hits a search asks for.
	maxNotasLista      = 200
	maxResultadosBusca = 20
)

type cartaoMemoria struct {
	ID, Titulo, Autor, Quando, Trecho string
	Tags                              []string
	Href                              string
}

// linkMemorias is the address of the list with the filters q and tag.
func linkMemorias(q, tag string) string {
	v := url.Values{}
	if q != "" {
		v.Set("q", q)
	}
	if tag != "" {
		v.Set("tag", tag)
	}
	if len(v) == 0 {
		return "/memorias"
	}
	return "/memorias?" + v.Encode()
}

// autorDe is the name that shows for the author of a note: the person of the
// agent, or the name of the agent when it is not on the list.
func autorDe(ags map[string]client.Agent, nome string) string {
	if a, ok := ags[nome]; ok && a.PersonName != "" {
		return umaLinha(a.PersonName)
	}
	return umaLinha(nome)
}

// memorias is "/memorias".
func (w *Server) memorias(rw http.ResponseWriter, r *http.Request) {
	busca := r.URL.Query().Get("q")
	if len([]rune(busca)) > maxBusca {
		busca = string([]rune(busca)[:maxBusca])
	}
	busca = strings.TrimSpace(busca)
	var cartoes []cartaoMemoria
	var basico bool
	ags, _ := w.m.agentes(r.Context()) // optional: without it the author shows by agent name
	add := func(id, titulo, autor string, tags []string, quando, trecho string) {
		c := cartaoMemoria{ID: id, Titulo: cmp.Or(umaLinha(titulo), inbox.MemSemTitulo), Autor: fmt.Sprintf(inbox.MemAutorFmt, autorDe(ags, autor)),
			Quando: fmt.Sprintf(inbox.MemAtualizadaFmt, quando), Trecho: umaLinha(trecho), Href: "/memorias/" + id}
		for _, g := range tags {
			c.Tags = append(c.Tags, umaLinha(g))
		}
		cartoes = append(cartoes, c)
	}
	// The tags of the filter come from what was read, before the filter.
	var todas []string
	var tagsDe [][]string
	if busca == "" {
		ns, err := w.s.API.Notes(r.Context(), "", "", maxNotasLista)
		if err != nil {
			w.falha(rw, err)
			return
		}
		for _, n := range ns {
			tagsDe = append(tagsDe, n.Tags)
			todas = append(todas, n.Tags...)
		}
		tag := tagValida(r.URL.Query().Get("tag"), todas)
		for i, n := range ns {
			if tag == "" || slices.Contains(tagsDe[i], tag) {
				add(n.ID, n.Title, n.Author, n.Tags, w.quando(n.UpdatedAt), "")
			}
		}
		w.renderMemorias(rw, busca, tag, todas, cartoes, false)
		return
	}
	res, err := w.s.API.SearchNotes(r.Context(), busca, maxResultadosBusca, false)
	if err != nil {
		w.falha(rw, err)
		return
	}
	basico = res.Engine == "basic"
	for _, h := range res.Results {
		todas = append(todas, h.Tags...)
	}
	tag := tagValida(r.URL.Query().Get("tag"), todas)
	for _, h := range res.Results {
		if tag == "" || slices.Contains(h.Tags, tag) {
			add(h.ID, h.Title, h.Author, h.Tags, w.quando(h.UpdatedAt), h.Snippet)
		}
	}
	w.renderMemorias(rw, busca, tag, todas, cartoes, basico)
}

// tagValida is tag if it is among the tags read, else "" (all).
func tagValida(tag string, todas []string) string {
	if slices.Contains(todas, tag) {
		return tag
	}
	return ""
}

func (w *Server) renderMemorias(rw http.ResponseWriter, busca, tag string, todas []string, cartoes []cartaoMemoria, basico bool) {
	slices.Sort(todas)
	filtros := []linkFiltro{{inbox.MemTodasTags, linkMemorias(busca, ""), tag == ""}}
	for _, g := range slices.Compact(todas) {
		filtros = append(filtros, linkFiltro{umaLinha(g), linkMemorias(busca, g), g == tag})
	}
	w.render(rw, http.StatusOK, "memorias", w.topo("memorias", ""), struct {
		Titulo, Sub, Busca, Tag, Placeholder, Buscar, Nova, VazioTitulo, VazioSub, AvisoBasica string
		Basico                                                                                 bool
		Tags                                                                                   []linkFiltro
		Cartoes                                                                                []cartaoMemoria
	}{inbox.MemTitulo, inbox.MemSub, busca, tag, inbox.MemBusca, inbox.MemBuscar, inbox.MemNova, inbox.MemVazioTitulo, inbox.MemVazioSub,
		inbox.MemAvisoBasica, basico, filtros, cartoes})
}

// memoria is "/memorias/{id}".
func (w *Server) memoria(rw http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if !idRe.MatchString(id) {
		w.erro(rw, http.StatusNotFound, "Não encontrado.", "")
		return
	}
	n, err := w.s.API.Note(r.Context(), id)
	if err != nil {
		w.falha(rw, err)
		return
	}
	ags, _ := w.m.agentes(r.Context())
	mine := n.Author == w.s.ID.Name
	var fmtd template.HTML
	ok := false
	if len(n.Body) <= mdsafe.Limit {
		fmtd, ok = mdsafe.Render(n.Body)
	}
	var tags []string
	for _, g := range n.Tags {
		tags = append(tags, umaLinha(g))
	}
	w.render(rw, http.StatusOK, "memoria", w.topo("memoria", ""), struct {
		ID, Titulo, Autor, Quando, Corpo, Voltar, Editar, Retirar, ConfirmaRetirar, AvisoTexto string
		Formatado                                                                              template.HTML
		TemFormatado, Minha                                                                    bool
		Tags                                                                                   []string
	}{id, cmp.Or(umaLinha(n.Title), inbox.MemSemTitulo), fmt.Sprintf(inbox.MemAutorFmt, autorDe(ags, n.Author)), fmt.Sprintf(inbox.MemAtualizadaFmt, w.quando(n.UpdatedAt)),
		n.Body, inbox.MemVoltar, inbox.MemEditar, inbox.MemRetirar, inbox.MemConfirmaRet, inbox.MemTextoAviso, fmtd, ok, mine, tags})
}

// memoriaNova is "/memorias/nova": the form of a new note, or, with ?de=ID, the
// form that edits a note of the person (the others get "not found").
func (w *Server) memoriaNova(rw http.ResponseWriter, r *http.Request) {
	titulo, tags, texto, api, enviar, cab := "", "", "", "/api/memorias", inbox.MemPublicar, inbox.MemFormTitulo
	if de := r.URL.Query().Get("de"); de != "" {
		if !idRe.MatchString(de) {
			w.erro(rw, http.StatusNotFound, "Não encontrado.", "")
			return
		}
		n, err := w.s.API.Note(r.Context(), de)
		if err != nil {
			w.falha(rw, err)
			return
		}
		if n.Author != w.s.ID.Name {
			w.erro(rw, http.StatusNotFound, "Não encontrado.", "")
			return
		}
		titulo, tags, texto, api, enviar, cab = n.Title, strings.Join(n.Tags, ", "), n.Body, "/api/memorias/"+de, inbox.MemSalvar, inbox.MemFormEditar
	}
	w.render(rw, http.StatusOK, "memoria-nova", w.topo("memoria-nova", ""), struct {
		Titulo, Sub, CampoTitulo, CampoTags, CampoTagsDica, CampoTexto, Enviar, Api, Voltar string
		ValorTitulo, ValorTags, ValorTexto                                                  string
		Segredos                                                                            segredosView
	}{cab, inbox.MemFormSub, inbox.MemCampoTitulo, inbox.MemCampoTags, inbox.MemCampoTagsDica, inbox.MemCampoTexto, enviar, api, inbox.MemVoltar,
		titulo, tags, texto, segredosView{Substituir: inbox.RevSubstituir}})
}

// notaDe reads and validates the fields of the form; false means the answer
// (422) was written.
func notaDe(rw http.ResponseWriter, titulo, tagsTxt, texto string) (client.NoteIn, bool) {
	var in client.NoteIn
	if strings.TrimSpace(titulo) == "" {
		recusa(rw, http.StatusUnprocessableEntity, inbox.MemErroTitulo)
		return in, false
	}
	if strings.TrimSpace(texto) == "" {
		recusa(rw, http.StatusUnprocessableEntity, inbox.MemErroTexto)
		return in, false
	}
	t, err := domain.NoteTitle(titulo)
	if err == nil {
		err = domain.NoteBody(texto)
	}
	var tags []string
	if err == nil {
		var raw []string
		for _, g := range strings.Split(tagsTxt, ",") {
			if g = strings.TrimSpace(g); g != "" {
				raw = append(raw, g)
			}
		}
		tags, err = domain.Tags(raw)
	}
	if err != nil {
		recusa(rw, http.StatusUnprocessableEntity, inbox.OneLine(err.Error()))
		return in, false
	}
	return client.NoteIn{Title: t, Body: texto, Tags: tags}, true
}

type memoriaIn struct {
	Titulo, Tags, Texto string
	Confirmar           bool
}

// memoriaPublicar is POST /api/memorias.
func (w *Server) memoriaPublicar(rw http.ResponseWriter, r *http.Request) {
	var in memoriaIn
	if !lerJSON(rw, r, &in) {
		return
	}
	n, ok := notaDe(rw, in.Titulo, in.Tags, in.Texto)
	if !ok || confirmarSegredo(rw, in.Confirmar, n.Title, n.Body) {
		return
	}
	nota, err := w.s.API.CreateNote(r.Context(), n)
	if err != nil {
		w.falhaJSON(rw, err)
		return
	}
	writeJSON(rw, http.StatusOK, map[string]any{"ok": true, "ir": "/memorias/" + nota.ID})
}

// memoriaEditar is POST /api/memorias/{id}: the author replaces title, tags and body.
func (w *Server) memoriaEditar(rw http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	var in memoriaIn
	if !lerJSON(rw, r, &in) {
		return
	}
	if !idRe.MatchString(id) {
		recusa(rw, http.StatusBadRequest, inbox.MemErroId)
		return
	}
	n, ok := notaDe(rw, in.Titulo, in.Tags, in.Texto)
	if !ok || confirmarSegredo(rw, in.Confirmar, n.Title, n.Body) {
		return
	}
	if _, err := w.s.API.UpdateNote(r.Context(), id, client.NotePatch{Title: &n.Title, Body: &n.Body, Tags: &n.Tags}); err != nil {
		w.falhaJSON(rw, err)
		return
	}
	writeJSON(rw, http.StatusOK, map[string]any{"ok": true, "ir": "/memorias/" + id})
}

// memoriaRetirar is POST /api/memorias/{id}/retirar.
func (w *Server) memoriaRetirar(rw http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if !idRe.MatchString(id) {
		recusa(rw, http.StatusBadRequest, inbox.MemErroId)
		return
	}
	if _, err := w.s.API.RetireNote(r.Context(), id); err != nil {
		w.falhaJSON(rw, err)
		return
	}
	writeJSON(rw, http.StatusOK, map[string]any{"ok": true, "ir": "/memorias"})
}
