package web

import (
	"net/http"
	"strings"
	"testing"

	"asterism/internal/client"
	"asterism/internal/core"
	"asterism/internal/inbox"
)

// publica puts a note on the network as the person of s.
func (f *fixture) publica(s *core.Session, titulo, corpo string, tags ...string) client.Note {
	f.t.Helper()
	n, err := s.API.CreateNote(f.ctx, client.NoteIn{Title: titulo, Body: corpo, Tags: tags})
	if err != nil {
		f.t.Fatalf("CreateNote = %v", err)
	}
	return n
}

func TestMemoriasLista(t *testing.T) {
	f, _ := newExe(t)
	a := f.publica(f.alice, "Como reiniciar o serviço", "passo a passo do **reinício**", "infra")
	b := f.publica(f.bob, "Receita de bolo", "farinha e ovos", "cozinha")

	page := f.get("/memorias")
	if page.Status != 200 {
		t.Fatalf("/memorias = %d", page.Status)
	}
	for _, quer := range []string{"Como reiniciar o serviço", "Receita de bolo", `href="/memorias/` + a.ID + `"`, `href="/memorias/` + b.ID + `"`,
		"por Pessoa alice", "por Pessoa bob", ">infra<", ">cozinha<", "atualizada ", `href="/memorias/nova"`, `<a href="/memorias" aria-current="page">`, inbox.MemBusca} {
		if !strings.Contains(page.Body, quer) {
			t.Errorf("/memorias não tem %q:\n%s", quer, page.Body)
		}
	}
	if strings.Contains(page.Body, "passo a passo") {
		t.Error("a lista mostra o corpo")
	}
	if strings.Index(page.Body, `href="/memorias">Memórias`) > strings.Index(page.Body, `href="/perfil"`) ||
		strings.Index(page.Body, `href="/agentes"`) > strings.Index(page.Body, `href="/memorias"`) {
		t.Error("o item Memórias não está entre Agentes e Perfil")
	}
	todoCampoComAutocompleteOff(t, page.Body)

	// filtro por tag; uma tag que não existe volta para todas
	r := f.get("/memorias?tag=infra")
	if !strings.Contains(r.Body, "Como reiniciar") || strings.Contains(r.Body, "Receita de bolo") {
		t.Errorf("filtro de tag:\n%s", r.Body)
	}
	if r = f.get("/memorias?tag=nada"); !strings.Contains(r.Body, "Receita de bolo") {
		t.Error("tag inexistente não voltou para todas")
	}

	// busca: o servidor de testes não tem motor, então vem o aviso do modo simples
	r = f.get("/memorias?q=bolo")
	if r.Status != 200 || !strings.Contains(r.Body, "Receita de bolo") || strings.Contains(r.Body, "Como reiniciar") || !strings.Contains(r.Body, inbox.MemAvisoBasica) {
		t.Errorf("busca = %d:\n%s", r.Status, r.Body)
	}
	if r = f.get("/memorias?q=inexistente"); !strings.Contains(r.Body, inbox.MemVazioTitulo) {
		t.Error("busca sem resultado não diz que está vazia")
	}
	if r = f.get("/memorias?q=" + strings.Repeat("x", 500)); r.Status != 200 {
		t.Errorf("busca longa = %d", r.Status)
	}
}

func TestMemoriaDetalhe(t *testing.T) {
	f, _ := newExe(t)
	n := f.publica(f.alice, "Nota <b>x</b>", "# Cabeçalho\n\n**negrito** <script>alert(1)</script>\n", "infra")

	page := f.get("/memorias/" + n.ID)
	if page.Status != 200 {
		t.Fatalf("detalhe = %d", page.Status)
	}
	if strings.Contains(page.Body, "<script>alert") || strings.Contains(page.Body, "<b>x</b>") {
		t.Errorf("HTML cru no detalhe:\n%s", page.Body)
	}
	for _, quer := range []string{"<strong>negrito</strong>", `class="md"`, "Nota &lt;b&gt;x&lt;/b&gt;", ">infra<"} {
		if !strings.Contains(page.Body, quer) {
			t.Errorf("detalhe não tem %q:\n%s", quer, page.Body)
		}
	}
	// o autor vê Editar e Retirar (com confirmação); outra pessoa não
	for _, quer := range []string{`href="/memorias/nova?de=` + n.ID + `"`, `data-api="/api/memorias/` + n.ID + `/retirar"`, "data-confirmar="} {
		if !strings.Contains(page.Body, quer) {
			t.Errorf("o autor não tem %q", quer)
		}
	}
	g := f.comoBob()
	other := g.get("/memorias/" + n.ID)
	if other.Status != 200 || strings.Contains(other.Body, "/retirar") || strings.Contains(other.Body, "nova?de=") {
		t.Errorf("outra pessoa vê as ações do autor (%d)", other.Status)
	}
	if r := g.get("/memorias/nova?de=" + n.ID); r.Status != 404 {
		t.Errorf("editar nota alheia = %d", r.Status)
	}
	if r := f.get("/memorias/nova?de=" + n.ID); r.Status != 200 || !strings.Contains(r.Body, `data-api="/api/memorias/`+n.ID+`"`) || !strings.Contains(r.Body, "Cabeçalho") {
		t.Errorf("formulário de edição = %d:\n%s", r.Status, r.Body)
	}
	if r := f.get("/memorias/nao_existe"); r.Status != 404 {
		t.Errorf("nota inexistente = %d", r.Status)
	}
	if r := f.get("/memorias/A..B"); r.Status != 404 {
		t.Errorf("id inválido = %d", r.Status)
	}
	// o corpo máximo da nota coincide com o limite do mdsafe; um corpo caro demais para o formato sai em texto puro
	big := f.publica(f.alice, "Grande", strings.Repeat("*a", 20000)+"<i>")
	// o formato recusado (corpo caro demais, ou referência repetida) abre em texto, com o aviso
	rep := f.publica(f.alice, "Repetida", "[a]: http://um.example\n[a]: http://dois.example\n\n[a] <i>")
	for nome, id := range map[string]string{"grande": big.ID, "recusada": rep.ID} {
		r := f.get("/memorias/" + id)
		if r.Status != 200 || strings.Contains(r.Body, "<i>") || !strings.Contains(r.Body, `class="cru"`) || strings.Contains(r.Body, `class="md"`) ||
			!strings.Contains(r.Body, inbox.MemTextoAviso) {
			t.Errorf("nota %s = %d:\n%s", nome, r.Status, r.Body)
		}
	}
	if r := f.get("/memorias/" + n.ID); strings.Contains(r.Body, inbox.MemTextoAviso) {
		t.Error("nota formatada mostra o aviso de texto")
	}
}

func TestMemoriaNova(t *testing.T) {
	f, _ := newExe(t)
	page := f.get("/memorias/nova")
	if page.Status != 200 {
		t.Fatalf("/memorias/nova = %d", page.Status)
	}
	for _, quer := range []string{inbox.MemFormTitulo, `data-campo="titulo"`, `data-campo="tags"`, `data-campo="texto"`, `data-api="/api/memorias"`, "data-lista-segredos", inbox.MemPublicar} {
		if !strings.Contains(page.Body, quer) {
			t.Errorf("/memorias/nova não tem %q", quer)
		}
	}
	todoCampoComAutocompleteOff(t, page.Body)
	todaAreaTemLista(t, page.Body)
}

func TestMemoriaEscrita(t *testing.T) {
	f, _ := newExe(t)
	ok := map[string]any{"titulo": "Título", "tags": "infra, Redes", "texto": "conteúdo"}
	troca := func(k string, v any) map[string]any {
		m := map[string]any{}
		for a, b := range ok {
			m[a] = b
		}
		m[k] = v
		return m
	}
	for nome, c := range map[string]struct {
		body map[string]any
		st   int
	}{
		"sem título":     {troca("titulo", "  "), 422},
		"sem texto":      {troca("texto", " \n"), 422},
		"título enorme":  {troca("titulo", strings.Repeat("x", 201)), 422},
		"tag inválida":   {troca("tags", "ok, não pode"), 422},
		"tag repetida":   {troca("tags", "a, a"), 422},
		"corpo enorme":   {troca("texto", strings.Repeat("x", 65<<10)), 422},
		"corpo inválido": {troca("titulo", []string{"x"}), 400},
	} {
		if st, m := f.api("/api/memorias", c.body); st != c.st || m["erro"] == nil {
			t.Errorf("%s = %d %v", nome, st, m)
		}
	}
	if ns, _ := f.alice.API.Notes(f.ctx, "", "", 10); len(ns) != 0 {
		t.Fatalf("pedido recusado publicou %d notas", len(ns))
	}

	// segredo: 409 e depois publica com a confirmação
	var ir string
	confirma(t, func(m map[string]any) (int, map[string]any) {
		st, r := f.api("/api/memorias", m)
		if s, _ := r["ir"].(string); s != "" {
			ir = s
		}
		return st, r
	}, troca("texto", "meu token "+tokenSegredo))
	ns, _ := f.alice.API.Notes(f.ctx, "", "", 10)
	if len(ns) != 1 || ir != "/memorias/"+ns[0].ID || ns[0].Author != "alice" {
		t.Fatalf("publicação = %v ir=%q", ns, ir)
	}
	id := ns[0].ID
	if got, _ := f.alice.API.Note(f.ctx, id); strings.Join(got.Tags, ",") != "infra,redes" || got.Title != "Título" {
		t.Errorf("nota = %+v", got)
	}

	// editar: só o autor
	if st, m := f.api("/api/memorias/"+id, map[string]any{"titulo": "Novo", "tags": "", "texto": "outro texto"}); st != 200 || m["ir"] != "/memorias/"+id {
		t.Fatalf("editar = %d %v", st, m)
	}
	if got, _ := f.alice.API.Note(f.ctx, id); got.Title != "Novo" || got.Body != "outro texto" || len(got.Tags) != 0 {
		t.Errorf("depois de editar = %+v", got)
	}
	g := f.comoBob()
	if st, _ := g.api("/api/memorias/"+id, ok); st != 403 {
		t.Errorf("bob editou nota alheia = %d", st)
	}
	if st, _ := g.api("/api/memorias/"+id+"/retirar", map[string]any{}); st != 403 {
		t.Errorf("bob retirou nota alheia = %d", st)
	}
	if st, m := f.api("/api/memorias/Z..", ok); st != 400 && st != 404 {
		t.Errorf("id inválido = %d %v", st, m)
	}

	// retirar
	if st, m := f.api("/api/memorias/"+id+"/retirar", map[string]any{}); st != 200 || m["ir"] != "/memorias" {
		t.Fatalf("retirar = %d %v", st, m)
	}
	if r := f.get("/memorias/" + id); r.Status != 404 {
		t.Errorf("nota retirada = %d", r.Status)
	}
	if r := f.get("/memorias"); strings.Contains(r.Body, "/memorias/"+id) {
		t.Error("nota retirada na lista")
	}
}

func TestMemoriaGuarda(t *testing.T) {
	f, _ := newExe(t)
	n := f.publica(f.alice, "T", "c")
	corpo := `{"titulo":"T","tags":"","texto":"c"}`
	for _, caminho := range []string{"/api/memorias", "/api/memorias/" + n.ID, "/api/memorias/" + n.ID + "/retirar"} {
		for nome, edit := range map[string]func(*http.Request){
			"sem X-Asterism": func(r *http.Request) { r.Header.Del("X-Asterism") },
			"sem Origin":     func(r *http.Request) { r.Header.Del("Origin") },
			"sem JSON":       func(r *http.Request) { r.Header.Set("Content-Type", "text/plain") },
		} {
			if r := f.postar(caminho, corpo, edit); r.Status != 403 && r.Status != 415 {
				t.Errorf("%s %s = %d", caminho, nome, r.Status)
			}
		}
		if r := f.get(caminho); r.Status != 405 {
			t.Errorf("GET %s = %d", caminho, r.Status)
		}
	}
	if got, _ := f.alice.API.Note(f.ctx, n.ID); got.Title != "T" {
		t.Error("um POST barrado alterou a nota")
	}
}
