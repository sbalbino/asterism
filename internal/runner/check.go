package runner

import (
	"cmp"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"asterism/internal/domain"
	"asterism/internal/home"
)

const tempFile = "<arquivo temporário>"

// Section é o resultado da conferência de um dos comandos (análise ou execução).
type Section struct {
	Kind    string   `json:"kind"`
	Preset  string   `json:"preset"`            // "" é personalizado
	Binary  string   `json:"binary,omitempty"`  // o executável resolvido
	Argv    []string `json:"argv,omitempty"`    // expandido com um pedido de exemplo
	Input   string   `json:"input,omitempty"`   // stdin, file ou arg
	Model   string   `json:"model,omitempty"`   // "" é o padrão da CLI
	Workdir string   `json:"workdir,omitempty"` // onde o comando roda
	Session string   `json:"session,omitempty"` // só se o argv usa {session}
	Timeout string   `json:"timeout,omitempty"`
	// Env são só os nomes: o valor pode ser um segredo.
	Env      []string `json:"env,omitempty"`
	Warnings []string `json:"warnings,omitempty"`
	Errors   []string `json:"errors,omitempty"`
}

// Report é o que o `asterism profile check` e o botão "Testar comando" mostram.
type Report struct {
	Eval Section `json:"eval"`
	Run  Section `json:"run"`
}

// OK diz se os dois comandos estão em condições de rodar.
func (r Report) OK() bool { return len(r.Eval.Errors) == 0 && len(r.Run.Errors) == 0 }

// Check confere o perfil sem executar nada e sem gravar arquivo: valida, acha o
// binário, confere o workdir e expande o argv com um pedido de exemplo. O
// system e o prompt aparecem abreviados e os arquivos temporários só por nome.
func Check(p home.Profile, asterismHome string) Report {
	return Report{Eval: checkOne(KindEval, p, asterismHome), Run: checkOne(KindRun, p, asterismHome)}
}

func checkOne(kind string, p home.Profile, asterismHome string) Section {
	sec := Section{Kind: kind}
	sp, err := resolve(kind, p)
	if err != nil {
		sec.Errors = append(sec.Errors, err.Error())
		return sec
	}
	sec.Preset, sec.Input, sec.Model, sec.Timeout = sp.Preset, sp.Input, sp.Model, sp.Timeout.String()
	sec.Warnings = Warnings(sp)
	for k := range sp.Env {
		sec.Env = append(sec.Env, k)
	}
	slices.Sort(sec.Env)

	if bin, err := ResolveCommand(sp.Argv[0]); err != nil {
		sec.Errors = append(sec.Errors, err.Error())
	} else {
		sec.Binary = bin
	}
	dir := sp.Workdir
	switch {
	case dir == "" && kind == KindRun:
		sec.Errors = append(sec.Errors, "profile has no workdir")
	case dir == "": // criado na primeira análise
		dir = filepath.Join(asterismHome, "run", "eval")
	default:
		if st, err := os.Stat(dir); err != nil || !st.IsDir() {
			sec.Errors = append(sec.Errors, fmt.Sprintf("workdir %q is not a directory", dir))
		}
	}
	sec.Workdir = dir

	in := Input{ThreadID: "thr_exemplo", TaskID: "tsk_exemplo", Title: "Pedido de exemplo", Requester: "exemplo",
		Messages: []Msg{{Sender: "exemplo", Kind: domain.Request, CreatedAt: time.Unix(0, 0), Body: "Corpo de exemplo."}}}
	system, prompt := sp.texts(p, in, Scope{Role: "dev", Tags: []string{"exemplo"}}, "exemplo")
	v := sp.newValues(in, dir, fmt.Sprintf("<system: %d caracteres>", utf8.RuneCountInString(system)))
	for _, n := range []string{"settings", "prompt_file", "output_file"} {
		v[n] = tempFile
	}
	if sp.Input == InputArg {
		v["prompt"] = fmt.Sprintf("<prompt: %d caracteres>", utf8.RuneCountInString(prompt))
	}
	sec.Argv = sp.expand(v)
	if sp.uses("session") {
		sec.Session = v["session"]
	}
	if sp.Input != InputArg {
		sec.Input += fmt.Sprintf(" (prompt de %d caracteres", utf8.RuneCountInString(prompt))
		if !sp.uses("system") {
			sec.Input += ", com o system no início"
		}
		sec.Input += ")"
	}
	return sec
}

// String é o relatório em texto, para a CLI e para a caixa do app.
func (r Report) String() string {
	var b strings.Builder
	for i, s := range []Section{r.Eval, r.Run} {
		if i > 0 {
			b.WriteByte('\n')
		}
		s.write(&b)
	}
	return b.String()
}

func (s Section) write(b *strings.Builder) {
	title := map[string]string{KindEval: "Análise", KindRun: "Execução"}[s.Kind]
	fmt.Fprintf(b, "%s\n", title)
	line := func(label, v string) {
		if v != "" {
			fmt.Fprintf(b, "  %s: %s\n", label, v)
		}
	}
	line("preset", cmp.Or(s.Preset, "personalizado"))
	line("binário", s.Binary)
	line("argv", ArgvLine(s.Argv))
	line("input", s.Input)
	line("modelo", cmp.Or(s.Model, "padrão da CLI"))
	line("workdir", s.Workdir)
	line("sessão", s.Session)
	line("timeout", s.Timeout)
	line("env", strings.Join(s.Env, ", "))
	for _, w := range s.Warnings {
		line("aviso", w)
	}
	for _, e := range s.Errors {
		line("erro", e)
	}
}
