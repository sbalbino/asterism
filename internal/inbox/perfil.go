package inbox

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"unicode"

	"asterism/internal/client"
	"asterism/internal/home"
	"asterism/internal/runner"
)

// As regras das telas de agentes, perfil e cadastro que não dependem de
// interface; a interface web as chama.

// FiltrarAgentes aplica a busca (pessoa, agente, identificador, função e tags),
// o "só online" e a tag; o agente eu (o do cadastro local) não entra.
func FiltrarAgentes(as []client.Agent, eu, busca string, soOnline bool, tag string) []client.Agent {
	q := strings.ToLower(strings.TrimSpace(busca))
	var out []client.Agent
	for _, a := range as {
		if a.Name == eu || (soOnline && !a.Online) {
			continue
		}
		if tag != "" && !slices.Contains(a.Tags, tag) {
			continue
		}
		if q != "" {
			alvo := strings.ToLower(strings.Join([]string{a.PersonName, a.AgentName, a.Name, a.Role, strings.Join(a.Tags, " ")}, " "))
			if !strings.Contains(alvo, q) {
				continue
			}
		}
		out = append(out, a)
	}
	return out
}

// OutrosAgentes são os agentes da rede menos o meu.
func OutrosAgentes(as []client.Agent, eu string) []client.Agent {
	return slices.DeleteFunc(slices.Clone(as), func(a client.Agent) bool { return a.Name == eu })
}

// TagsDosAgentes são as tags dos agentes, sem repetir e em ordem.
func TagsDosAgentes(as []client.Agent) []string {
	set := map[string]bool{}
	for _, a := range as {
		for _, g := range a.Tags {
			set[g] = true
		}
	}
	tags := make([]string, 0, len(set))
	for g := range set {
		tags = append(tags, g)
	}
	slices.Sort(tags)
	return tags
}

// Iniciais devolve a primeira letra de cada uma das duas primeiras palavras, em
// maiúsculas. Nome vazio dá "?".
func Iniciais(nome string) string {
	var out []rune
	for _, p := range strings.Fields(nome) {
		if len(out) == 2 {
			break
		}
		out = append(out, unicode.ToUpper([]rune(p)[0]))
	}
	if len(out) == 0 {
		return "?"
	}
	return string(out)
}

// Grupos8 escreve a impressão digital em grupos de 8 caracteres.
func Grupos8(fp string) string {
	var sb strings.Builder
	r := []rune(fp)
	for i := 0; i < len(r); i += 8 {
		if i > 0 {
			sb.WriteByte(' ')
		}
		sb.WriteString(string(r[i:min(i+8, len(r))]))
	}
	return sb.String()
}

// PrimeiroNome é a primeira palavra do nome da pessoa.
func PrimeiroNome(s string) string {
	if f := strings.Fields(s); len(f) > 0 {
		return OneLine(f[0])
	}
	return ""
}

// CheckWorkspace exige um diretório que existe e devolve o caminho absoluto.
func CheckWorkspace(p string) (string, error) {
	p = strings.TrimSpace(p)
	if p == "" {
		return "", errors.New(CadWorkspaceInvalido)
	}
	abs, err := filepath.Abs(p)
	if err != nil {
		return "", errors.New(CadWorkspaceInvalido)
	}
	if fi, err := os.Stat(abs); err != nil || !fi.IsDir() {
		return "", errors.New(CadWorkspaceInvalido)
	}
	return abs, nil
}

// SplitTags separa as tags digitadas, por vírgula, sem as vazias.
func SplitTags(s string) []string {
	out := []string{}
	for _, p := range strings.Split(s, ",") {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}

// Os presets de uma seção de comando, na ordem em que as telas os listam.
const (
	PresetClaude = iota
	PresetCodex
	PresetPersonalizado
)

// IndiceDe é o índice de uma lista de opções; fora dela, o primeiro.
func IndiceDe(opcoes []string, v string) int { return max(slices.Index(opcoes, v), 0) }

// ModeloParaTela converte o EvalModel do perfil ("", "haiku", "sonnet", "same"
// ou outro nome) no texto do campo. Vazio é haiku só no preset claude.
func ModeloParaTela(m string, claude bool) string {
	switch m {
	case "":
		if claude {
			return PerModelos[0]
		}
	case "same":
		return PerModelos[2]
	}
	return m
}

// ModeloDaTela é o inverso: "o mesmo da execução" é "same".
func ModeloDaTela(s string) string {
	s = strings.TrimSpace(s)
	if s == PerModelos[2] {
		return "same"
	}
	return s
}

// ModeloSugerido diz se m é um dos modelos que a tela sugere para o Claude.
func ModeloSugerido(m string) bool {
	m = strings.TrimSpace(m)
	for _, x := range append(PerModelos[:2:2], PerModelosExecucao[:]...) {
		if m == x {
			return true
		}
	}
	return false
}

// SpecModel é o modelo de um comando do perfil.
func SpecModel(cs *home.CommandSpec) string {
	if cs == nil {
		return ""
	}
	return cs.Model
}

// ArgvTexto escreve o argv um argumento por linha; o argumento vazio vira "".
func ArgvTexto(argv []string) string {
	linhas := make([]string, len(argv))
	for i, a := range argv {
		linhas[i] = a
		if a == "" {
			linhas[i] = `""`
		}
	}
	return strings.Join(linhas, "\n")
}

// ArgvDeTexto é o inverso: linhas em branco somem e "" é o argumento vazio. Um
// caminho relativo no programa vira absoluto (valeria contra o workdir).
func ArgvDeTexto(t string) []string {
	var argv []string
	for _, l := range strings.Split(strings.ReplaceAll(t, "\r", ""), "\n") {
		switch l = strings.TrimSpace(l); l {
		case "":
		case `""`:
			argv = append(argv, "")
		default:
			argv = append(argv, l)
		}
	}
	if len(argv) > 0 && strings.ContainsAny(argv[0], `/\`) {
		if abs, err := filepath.Abs(argv[0]); err == nil {
			argv[0] = abs
		}
	}
	return argv
}

// SecaoCampos é o que uma tela mostra de um dos dois comandos do agente.
type SecaoCampos struct {
	Preset int    // PresetClaude, PresetCodex ou PresetPersonalizado
	Modelo string // o texto do campo de modelo
	Argv   string // um argumento por linha (só vale no Personalizado)
	Input  int    // 0 stdin, 1 arquivo, 2 argumento
	Sessao string // só na execução
}

// CarregarSecao é o inverso de SpecDe: o que a tela mostra de um comando do
// perfil. modelo é o texto do campo de modelo para o preset mostrado.
func CarregarSecao(cs *home.CommandSpec, modelo func(preset int) string) SecaoCampos {
	var c SecaoCampos
	var input string
	if cs != nil {
		input = cs.Input
		switch {
		case len(cs.Argv) > 0:
			c.Preset = PresetPersonalizado
		case cs.Preset == runner.PresetCodex:
			c.Preset = PresetCodex
		}
		c.Sessao = cs.Session
		if c.Preset == PresetPersonalizado {
			c.Argv = ArgvTexto(cs.Argv)
		}
	}
	c.Input = map[string]int{"": 0, runner.InputStdin: 0, runner.InputFile: 1, runner.InputArg: 2}[input]
	c.Modelo = modelo(c.Preset)
	return c
}

// SpecDe devolve o comando como a seção o descreve, sobre atual (que guarda o
// que a tela não edita: workdir, env e tempo limite). Nil quando é o padrão. O
// modelo da análise não passa por aqui: é o EvalModel do perfil.
func SpecDe(kind string, c SecaoCampos, atual *home.CommandSpec) *home.CommandSpec {
	var cs home.CommandSpec
	if atual != nil {
		cs = *atual
	}
	switch idx := max(c.Preset, PresetClaude); idx {
	case PresetClaude, PresetCodex:
		cs.Preset, cs.Argv, cs.Input = []string{runner.PresetClaude, runner.PresetCodex}[idx], nil, ""
	default:
		cs.Preset, cs.Argv = "", ArgvDeTexto(c.Argv)
		if len(cs.Argv) == 0 {
			cs.Argv = []string{""} // o erro "argv vazio" em vez de voltar ao preset
		}
		cs.Input = []string{"", runner.InputFile, runner.InputArg}[min(max(c.Input, 0), 2)]
	}
	if kind == runner.KindRun {
		cs.Model, cs.Session = strings.TrimSpace(c.Modelo), strings.TrimSpace(c.Sessao)
	}
	if (cs.Preset == "" || cs.Preset == runner.PresetClaude) && cs.Argv == nil && cs.Input == "" && cs.Workdir == "" &&
		cs.Session == "" && cs.Model == "" && len(cs.Env) == 0 && cs.TimeoutMinutes == 0 {
		return nil // o padrão: o perfil fica como o de antes
	}
	return &cs
}

// PresetMudou cuida da troca de preset de uma seção (ultimo era o anterior):
// ao ir para o Personalizado, o argv parte do que o preset anterior era; ao ir
// para o Codex, o modelo sugerido do Claude sai; ao voltar ao Claude, a análise
// volta ao haiku. command é o binário do preset claude do perfil.
func PresetMudou(kind string, idx, ultimo int, argv, modelo, command string) (novoArgv, novoModelo string) {
	novoArgv, novoModelo = argv, modelo
	switch {
	case idx == PresetPersonalizado && strings.TrimSpace(argv) == "":
		ant := runner.PresetClaude
		if ultimo == PresetCodex {
			ant = runner.PresetCodex
		}
		novoArgv = ArgvTexto(runner.PresetArgv(kind, ant, command))
	case idx == PresetCodex && ModeloSugerido(modelo):
		novoModelo = ""
	case idx == PresetClaude && kind == runner.KindEval && strings.TrimSpace(modelo) == "":
		novoModelo = PerModelos[0]
	}
	return
}

// ValidarSecao confere o comando de uma seção do perfil (o modelo não pode ter
// espaços): nil quando está em condições de gravar.
func ValidarSecao(kind string, prof home.Profile, modelo string) error {
	resolve := runner.ResolveEval
	if kind == runner.KindRun {
		resolve = runner.ResolveRun
	}
	_, err := resolve(prof)
	if err == nil && strings.IndexFunc(ModeloDaTela(modelo), unicode.IsSpace) >= 0 {
		err = errors.New(PerErroModelo)
	}
	return err
}

// AvisosSecao são os avisos de proteção do comando de uma seção, já com o
// prefixo da tela; vazio quando o comando é inválido (o erro é de ValidarSecao).
func AvisosSecao(kind string, prof home.Profile) []string {
	resolve := runner.ResolveEval
	if kind == runner.KindRun {
		resolve = runner.ResolveRun
	}
	var linhas []string
	if sp, err := resolve(prof); err == nil {
		for _, w := range runner.Warnings(sp) {
			linhas = append(linhas, fmt.Sprintf(PerAvisoFmt, w))
		}
	}
	return linhas
}
