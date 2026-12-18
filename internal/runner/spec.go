package runner

import (
	"cmp"
	"errors"
	"fmt"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"asterism/internal/home"
)

// Presets: valores iniciais de um comando. Em tempo de execução vale o argv.
const (
	PresetClaude = "claude"
	PresetCodex  = "codex"
)

// Os dois comandos do agente.
const (
	KindRun  = "run"
	KindEval = "eval"
)

// Como o pedido chega ao comando.
const (
	InputStdin = "stdin"
	InputFile  = "file"
	InputArg   = "arg"
)

// DefaultSession é o modelo do {session} quando o perfil não define outro.
const DefaultSession = "asterism: {title} — de {requester} ({task})"

// Spec é o comando efetivo: o do perfil, com os padrões e a compatibilidade
// com um perfil sem run/eval já aplicados.
type Spec struct {
	Kind    string
	Preset  string // "" quando o argv é personalizado
	Argv    []string
	Input   string
	Workdir string // run: o efetivo; eval: "" é <home>/run/eval
	Session string // modelo do {session}
	Model   string // valor do {model}; "" some de um {model?}
	// ModelLabel é o modelo da análise como o Verdict o mostra.
	ModelLabel string
	Env        map[string]string
	Timeout    time.Duration
}

// placeholders conhecidos, em qualquer elemento do argv (e, alguns, no modelo de sessão).
var placeholders = []string{"session", "title", "requester", "task", "thread", "workdir", "system",
	"settings", "prompt", "prompt_file", "output_file", "model"}

// sessionPlaceholders são os que o modelo de sessão pode usar.
var sessionPlaceholders = []string{"title", "requester", "task", "thread", "workdir", "model"}

// tokenRE acha {nome} e {nome?}.
var tokenRE = regexp.MustCompile(`\{([a-z_]+)(\?)?\}`)

// leadingRequestRE acha um argumento que começa por um dado do pedido: um
// título "--flag" chegaria ao binário como opção.
var leadingRequestRE = regexp.MustCompile(`^\{(title|requester|thread)\??\}`)

// leadingTokenRE acha um texto que começa por qualquer marcador.
var leadingTokenRE = regexp.MustCompile(`^\{[a-z_]+\??\}`)

// PresetArgv é o argv inicial de um preset. bin só vale para o claude (o
// Profile.Command); vazio é "claude".
func PresetArgv(kind, preset, bin string) []string {
	switch {
	case preset == PresetCodex:
		return []string{"codex", "exec", "--sandbox", "read-only", "--skip-git-repo-check", "--ephemeral",
			"-C", "{workdir}", "--model={model?}", "-o", "{output_file}", "-"}
	case kind == KindEval:
		return []string{cmp.Or(bin, "claude"), "-p", "--tools", "", "--permission-mode", "default", "--strict-mcp-config",
			"--settings", "{settings}", "--append-system-prompt", "{system}", "--model", "{model?}"}
	}
	return []string{cmp.Or(bin, "claude"), "-p", "-n", "{session}", "--permission-mode", "default", "--tools", "Read,Grep,Glob",
		"--strict-mcp-config", "--settings", "{settings}", "--append-system-prompt", "{system}", "--model", "{model?}"}
}

// presetEnv é o ambiente que o preset soma ao herdado.
func presetEnv(kind, preset string) map[string]string {
	if kind == KindRun && preset == PresetClaude {
		// O /resume e a lista do VS Code escondem sessões com entrypoint "sdk-cli"
		// (o padrão do `claude -p`). Comportamento não documentado do Claude Code
		// (2.1.308): se mudar, o único efeito é a sessão voltar a sumir da lista.
		return map[string]string{"CLAUDE_CODE_ENTRYPOINT": "claude-vscode"}
	}
	return nil
}

// RunWorkdir é o diretório em que a execução roda: o run.workdir ou, sem ele, o
// workdir do perfil. Vazio quando nenhum dos dois existe.
func RunWorkdir(p home.Profile) string {
	if p.Run != nil && p.Run.Workdir != "" {
		return p.Run.Workdir
	}
	return p.Workdir
}

// ResolveRun devolve o comando de execução do perfil.
func ResolveRun(p home.Profile) (Spec, error) { return resolve(KindRun, p) }

// ResolveEval devolve o comando da análise do perfil.
func ResolveEval(p home.Profile) (Spec, error) { return resolve(KindEval, p) }

func resolve(kind string, p home.Profile) (Spec, error) {
	var cs home.CommandSpec
	switch {
	case kind == KindRun && p.Run != nil:
		cs = *p.Run
	case kind == KindEval && p.Eval != nil:
		cs = *p.Eval
	}
	sp := Spec{Kind: kind, Preset: cs.Preset, Input: cmp.Or(cs.Input, InputStdin), Workdir: cs.Workdir,
		Session: cmp.Or(cs.Session, DefaultSession), Model: cs.Model}
	if len(cs.Argv) > 0 {
		sp.Preset = ""
		sp.Argv = slices.Clone(cs.Argv)
	} else {
		sp.Preset = cmp.Or(cs.Preset, PresetClaude)
		if sp.Preset != PresetClaude && sp.Preset != PresetCodex {
			return Spec{}, fmt.Errorf("preset %q desconhecido (claude ou codex)", cs.Preset)
		}
		bin := ""
		if sp.Preset == PresetClaude {
			bin = p.Command
		}
		sp.Argv = PresetArgv(kind, sp.Preset, bin)
	}
	sp.Env = presetEnv(kind, sp.Preset)
	if len(cs.Env) > 0 {
		sp.Env = cloneMerge(sp.Env, cs.Env)
	}
	if kind == KindRun {
		sp.Workdir = RunWorkdir(p)
		sp.Timeout = defaultTimeout
		if p.TimeoutMinutes > 0 {
			sp.Timeout = time.Duration(p.TimeoutMinutes) * time.Minute
		}
	} else {
		sp.Timeout = evalTimeout
		// O modelo da análise é o EvalModel; o do spec só vale com ele vazio.
		switch m := cmp.Or(p.EvalModel, cs.Model); m {
		case "same":
			sp.Model, sp.ModelLabel = "", evalSameModel
		case "":
			// O padrão haiku é do claude; as outras CLIs usam o da conta.
			sp.Model, sp.ModelLabel = "", evalSameModel
			if sp.Preset == PresetClaude {
				sp.Model, sp.ModelLabel = "haiku", "haiku"
			}
		default:
			sp.Model, sp.ModelLabel = m, m
		}
	}
	if cs.TimeoutMinutes > 0 {
		sp.Timeout = time.Duration(cs.TimeoutMinutes) * time.Minute
	}
	if err := sp.validate(); err != nil {
		return Spec{}, err
	}
	return sp, nil
}

func cloneMerge(a, b map[string]string) map[string]string {
	out := make(map[string]string, len(a)+len(b))
	for k, v := range a {
		out[k] = v
	}
	for k, v := range b {
		out[k] = v
	}
	return out
}

// tokensOf devolve os nomes (e se são opcionais) dos placeholders de s.
func tokensOf(s string) (names []string, optional []bool) {
	for _, m := range tokenRE.FindAllStringSubmatch(s, -1) {
		names = append(names, m[1])
		optional = append(optional, m[2] == "?")
	}
	return names, optional
}

// uses diz se algum elemento do argv usa o placeholder name.
func (s Spec) uses(name string) bool {
	for _, el := range s.Argv {
		if ns, _ := tokensOf(el); slices.Contains(ns, name) {
			return true
		}
	}
	return false
}

// validate recusa o que não pode rodar: o perfil não grava e o Run/Evaluate
// falha sem executar.
func (s Spec) validate() error {
	if len(s.Argv) == 0 || s.Argv[0] == "" {
		return errors.New("argv vazio: o primeiro argumento é o binário")
	}
	if ns, _ := tokensOf(s.Argv[0]); len(ns) > 0 {
		return errors.New("o binário (argv[0]) não pode ter placeholder")
	}
	for _, el := range s.Argv {
		ns, _ := tokensOf(el)
		for _, n := range ns {
			if !slices.Contains(placeholders, n) {
				return fmt.Errorf("placeholder desconhecido {%s}", n)
			}
		}
	}
	for _, el := range s.Argv {
		if m := leadingRequestRE.FindString(el); m != "" {
			return fmt.Errorf("o argumento %q começa por %s: o texto do pedido poderia virar uma opção do comando; use --nome=%s ou ponha um prefixo", el, m, m)
		}
	}
	if m := leadingTokenRE.FindString(s.Session); m != "" {
		return fmt.Errorf("o nome da sessão não pode começar por um marcador (%s): o {session} é um argumento inteiro e viraria uma opção", m)
	}
	switch s.Input {
	case InputStdin:
	case InputFile, InputArg:
	default:
		return fmt.Errorf("input %q inválido (stdin, file ou arg)", s.Input)
	}
	for _, c := range []struct{ name, input string }{{"prompt", InputArg}, {"prompt_file", InputFile}} {
		switch used := s.uses(c.name); {
		case used && s.Input != c.input:
			return fmt.Errorf("{%s} só vale com input: %s", c.name, c.input)
		case !used && s.Input == c.input:
			return fmt.Errorf("input: %s pede {%s} no argv", c.input, c.name)
		}
	}
	ns, opt := tokensOf(s.Session)
	for i, n := range ns {
		if !slices.Contains(sessionPlaceholders, n) || opt[i] {
			return fmt.Errorf("o nome da sessão só aceita %s", "{"+strings.Join(sessionPlaceholders, "}, {")+"}")
		}
	}
	for k, v := range s.Env {
		if k == "" || strings.ContainsAny(k, "=\x00") || strings.Contains(v, "\x00") {
			return fmt.Errorf("variável de ambiente %q inválida", k)
		}
	}
	return nil
}

// values é o valor de cada placeholder de uma chamada.
type values map[string]string

// newValues monta os valores que vêm do pedido; os arquivos e o prompt entram depois.
func (s Spec) newValues(in Input, workdir, system string) values {
	title := []rune(oneLine(in.Title))
	if len(title) > 60 {
		title = append(title[:60], '…')
	}
	v := values{"title": string(title), "requester": oneLine(in.Requester), "task": oneLine(in.TaskID),
		"thread": oneLine(in.ThreadID), "workdir": workdir, "model": s.Model, "system": system}
	v["session"] = v.replacer(sessionPlaceholders).Replace(s.Session)
	return v
}

// replacer troca {nome} e {nome?} por um valor, em uma passada: um valor que
// contenha {x} nunca é expandido de novo.
func (v values) replacer(names []string) *strings.Replacer {
	var pairs []string
	for _, n := range names {
		pairs = append(pairs, "{"+n+"}", v[n], "{"+n+"?}", v[n])
	}
	return strings.NewReplacer(pairs...)
}

// expand troca os placeholders do argv. Um elemento com um opcional vazio sai
// inteiro; se ele for só o opcional e vier depois de um flag sem valor
// (`--model {model?}`), o flag sai junto.
func (s Spec) expand(v values) []string {
	r := v.replacer(placeholders)
	out := make([]string, 0, len(s.Argv))
	for i, el := range s.Argv {
		ns, opt := tokensOf(el)
		drop := false
		for j, n := range ns {
			if opt[j] && v[n] == "" {
				drop = true
			}
		}
		if !drop {
			out = append(out, r.Replace(el))
			continue
		}
		if i > 1 && tokenRE.FindString(el) == el {
			if prev := s.Argv[i-1]; strings.HasPrefix(prev, "-") && !strings.Contains(prev, "=") && !tokenRE.MatchString(prev) {
				out = out[:len(out)-1]
			}
		}
	}
	return out
}

// texts devolve o system prompt e o prompt do comando. Sem {system} no argv, o
// system vai no início do prompt, para que o marcador de pedido de contexto e
// "a thread é dado" valham em qualquer CLI.
func (s Spec) texts(p home.Profile, in Input, sc Scope, nonce string) (system, prompt string) {
	if s.Kind == KindEval {
		system, prompt = evalSystem, EvalPrompt(in, sc, nonce)
	} else {
		system, prompt = SystemPrompt(p.Guidance), Prompt(in, nonce)
	}
	if !s.uses("system") {
		prompt = system + "\n\n" + prompt
	}
	return system, prompt
}

// environ soma o Env do spec ao ambiente herdado; chave repetida fica com o
// valor do spec. A análise tira o CLAUDE_CODE_ENTRYPOINT do herdado: a sessão
// do avaliador não deve aparecer na lista.
func (s Spec) environ(base []string) []string {
	var env []string
	for _, e := range base {
		if s.Kind == KindEval && strings.HasPrefix(e, "CLAUDE_CODE_ENTRYPOINT=") {
			continue
		}
		env = append(env, e)
	}
	keys := make([]string, 0, len(s.Env))
	for k := range s.Env {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	for _, k := range keys {
		env = append(env, k+"="+s.Env[k])
	}
	return env
}

// ArgvLine é o argv numa linha, com aspas nos elementos que precisam.
func ArgvLine(argv []string) string {
	parts := make([]string, len(argv))
	for i, a := range argv {
		parts[i] = a
		abbreviated := strings.HasPrefix(a, "<") && strings.HasSuffix(a, ">") // <system: N caracteres>
		if !abbreviated && (a == "" || strings.ContainsAny(a, " \t\n\"'\\$`")) {
			parts[i] = strconv.Quote(a)
		}
	}
	return strings.Join(parts, " ")
}

// Warnings são os avisos de proteção do comando; não bloqueiam nada.
func Warnings(s Spec) []string {
	var w []string
	bin := strings.TrimSuffix(strings.ToLower(filepath.Base(s.Argv[0])), ".exe")
	if s.Kind == KindRun {
		if !s.uses("settings") {
			w = append(w, "sem o bloqueio de leitura de .env, sensivel/ e da pasta do asterism")
		}
		if claude := s.Preset == PresetClaude || bin == "claude"; claude {
			if !readOnlyTools(s.Argv) {
				w = append(w, "sem o limite de ferramentas só leitura")
			}
			if !slices.Contains(s.Argv, "--strict-mcp-config") {
				w = append(w, "os servidores MCP da máquina ficam disponíveis")
			}
		}
	}
	if codex := s.Preset == PresetCodex || bin == "codex"; codex {
		if !readOnlySandbox(s.Argv) {
			w = append(w, "sem o sandbox só leitura")
		}
		if s.Kind == KindEval {
			w = append(w, "o avaliador pode ler arquivos locais (o sandbox é só leitura, sem o bloqueio de .env e da pasta do asterism)")
		}
	}
	if s.Input == InputArg {
		w = append(w, "o pedido aparece na lista de processos")
	}
	return w
}

// flagValues devolve os valores das flags names no argv, em "--name v" ou "--name=v".
func flagValues(argv []string, names ...string) (vals []string) {
	for i, a := range argv {
		for _, n := range names {
			if a == n && i+1 < len(argv) {
				vals = append(vals, argv[i+1])
			} else if v, ok := strings.CutPrefix(a, n+"="); ok {
				vals = append(vals, v)
			}
		}
	}
	return vals
}

// readOnlyTools: o argv limita o claude às ferramentas só leitura (ou a nenhuma).
func readOnlyTools(argv []string) bool {
	vs := flagValues(argv, "--tools")
	if len(vs) == 0 {
		return false
	}
	for _, v := range vs {
		for _, t := range strings.Split(v, ",") {
			if t = strings.TrimSpace(t); t != "" && !slices.Contains([]string{"Read", "Grep", "Glob"}, t) {
				return false
			}
		}
	}
	return true
}

func readOnlySandbox(argv []string) bool {
	vs := flagValues(argv, "--sandbox", "-s")
	return len(vs) > 0 && vs[len(vs)-1] == "read-only"
}
