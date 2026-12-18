package inbox

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"asterism/internal/client"
	"asterism/internal/home"
	"asterism/internal/runner"
)

func TestCheckWorkspace(t *testing.T) {
	dir := t.TempDir()
	if got, err := CheckWorkspace(dir); err != nil || got != dir {
		t.Fatalf("CheckWorkspace(dir) = %q, %v", got, err)
	}
	if got, err := CheckWorkspace("  " + dir + " "); err != nil || got != dir {
		t.Fatalf("com espaços = %q, %v", got, err)
	}
	f := filepath.Join(dir, "f")
	os.WriteFile(f, nil, 0o600)
	for _, bad := range []string{"", "  ", filepath.Join(dir, "nope"), f} {
		if _, err := CheckWorkspace(bad); err == nil {
			t.Errorf("accepted %q", bad)
		}
	}
}

func TestFiltrarAgentes(t *testing.T) {
	as := []client.Agent{
		{Name: "bob", PersonName: "Bob Lima", Role: "dev", Tags: []string{"infra"}, Online: true},
		{Name: "alice", PersonName: "Alice Souza", AgentName: "atlas", Role: "ops", Tags: []string{"k8s", "infra"}},
		{Name: "carol", PersonName: "Carol", Role: "dev", Online: true},
	}
	nomes := func(l []client.Agent) string {
		var n []string
		for _, a := range l {
			n = append(n, a.Name)
		}
		return strings.Join(n, ",")
	}
	for _, c := range []struct {
		busca  string
		online bool
		tag    string
		want   string
	}{
		{"", false, "", "bob,carol"}, // o meu (alice) não entra
		{"", true, "", "bob,carol"},
		{"", false, "infra", "bob"},
		{"atlas", false, "", ""},
		{"DEV", true, "", "bob,carol"},
		{"nada", false, "", ""},
	} {
		if got := nomes(FiltrarAgentes(as, "alice", c.busca, c.online, c.tag)); got != c.want {
			t.Errorf("filtrar(%q, %v, %q) = %q, want %q", c.busca, c.online, c.tag, got, c.want)
		}
	}
	if got := strings.Join(TagsDosAgentes(OutrosAgentes(as, "alice")), ","); got != "infra" {
		t.Errorf("tags dos outros = %q", got)
	}
}

func TestArgvDeTexto(t *testing.T) {
	got := ArgvDeTexto("./bin/agente\n-p\nsem-barra")
	if !filepath.IsAbs(got[0]) || !strings.HasSuffix(filepath.ToSlash(got[0]), "/bin/agente") || got[1] != "-p" {
		t.Errorf("argv = %q", got)
	}
	if got := ArgvDeTexto("claude\n-p"); got[0] != "claude" {
		t.Errorf("sem barra mudou: %q", got)
	}
	if got := ArgvDeTexto("meu-agente\r\n-p\r\n\r\n\"\"\r\n"); !reflect.DeepEqual(got, []string{"meu-agente", "-p", ""}) {
		t.Errorf("CRLF e vazio: %q", got)
	}
	if got := ArgvTexto([]string{"a", "", "b"}); got != "a\n\"\"\nb" {
		t.Errorf("ArgvTexto = %q", got)
	}
}

func TestSpecDePadraoENulo(t *testing.T) {
	if got := SpecDe(runner.KindEval, SecaoCampos{}, nil); got != nil {
		t.Errorf("o padrão devia ser nil: %+v", got)
	}
	got := SpecDe(runner.KindRun, SecaoCampos{Preset: PresetPersonalizado, Argv: "meu-agente\n-p\n{prompt_file}", Input: 1, Modelo: " x ", Sessao: "s {title}"},
		&home.CommandSpec{Workdir: "/w", TimeoutMinutes: 7})
	want := &home.CommandSpec{Argv: []string{"meu-agente", "-p", "{prompt_file}"}, Input: "file", Model: "x", Session: "s {title}", Workdir: "/w", TimeoutMinutes: 7}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("spec = %+v", got)
	}
	// o argv vazio no Personalizado vira o erro "argv vazio", não o preset
	if got := SpecDe(runner.KindRun, SecaoCampos{Preset: PresetPersonalizado}, nil); got == nil || len(got.Argv) != 1 || got.Argv[0] != "" {
		t.Errorf("argv vazio = %+v", got)
	}
}

func TestPresetMudou(t *testing.T) {
	// ao ir para o Personalizado, o argv parte do preset anterior
	argv, _ := PresetMudou(runner.KindRun, PresetPersonalizado, PresetCodex, "", "", "")
	if !strings.HasPrefix(argv, "codex\nexec\n--sandbox\nread-only\n") {
		t.Errorf("argv do codex: %q", argv)
	}
	argv, _ = PresetMudou(runner.KindRun, PresetPersonalizado, PresetClaude, " ", "", "")
	if !strings.HasPrefix(argv, "claude\n-p\n") {
		t.Errorf("argv do claude: %q", argv)
	}
	if argv, _ := PresetMudou(runner.KindRun, PresetPersonalizado, PresetClaude, "meu\n-p", "", ""); argv != "meu\n-p" {
		t.Errorf("argv digitado mudou: %q", argv)
	}
	// o modelo sugerido do Claude sai no Codex; a análise volta ao haiku no Claude
	if _, m := PresetMudou(runner.KindEval, PresetCodex, PresetClaude, "", "haiku", ""); m != "" {
		t.Errorf("modelo no codex = %q", m)
	}
	if _, m := PresetMudou(runner.KindRun, PresetCodex, PresetClaude, "", "gpt-x", ""); m != "gpt-x" {
		t.Errorf("modelo próprio mudou: %q", m)
	}
	if _, m := PresetMudou(runner.KindEval, PresetClaude, PresetCodex, "", " ", ""); m != PerModelos[0] {
		t.Errorf("análise de volta ao claude = %q", m)
	}
	if _, m := PresetMudou(runner.KindRun, PresetClaude, PresetCodex, "", "", ""); m != "" {
		t.Errorf("a execução não ganha haiku: %q", m)
	}
}

func TestModelosDaTela(t *testing.T) {
	if ModeloParaTela("", true) != "haiku" || ModeloParaTela("", false) != "" || ModeloParaTela("same", true) != PerModelos[2] || ModeloParaTela("x", true) != "x" {
		t.Error("ModeloParaTela")
	}
	if ModeloDaTela(" "+PerModelos[2]+" ") != "same" || ModeloDaTela(" opus ") != "opus" {
		t.Error("ModeloDaTela")
	}
	if err := ValidarSecao(runner.KindRun, home.Profile{Workdir: t.TempDir()}, "dois nomes"); err == nil || err.Error() != PerErroModelo {
		t.Errorf("modelo com espaço: %v", err)
	}
	if err := ValidarSecao(runner.KindRun, home.Profile{Workdir: t.TempDir()}, "opus"); err != nil {
		t.Errorf("modelo válido: %v", err)
	}
}
