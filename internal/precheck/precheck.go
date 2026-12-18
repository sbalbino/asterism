// Package precheck faz a pré-avaliação de um pedido recebido: só código, sem
// agente e sem tokens. Mostra o diagnóstico e alerta; não bloqueia o aceite.
// Porta as regras do protótipo aprovado para RE2.
package precheck

import (
	"fmt"
	"regexp"
	"sort"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Level é a gravidade de um achado.
type Level string

const (
	High   Level = "alto"
	Medium Level = "medio"
	OK     Level = "ok"
	Info   Level = "info"
)

// Finding é um achado da pré-avaliação.
// Code: "invisible", "injection" (Detail=trecho), "shell", "sensitive-file",
// "credentials", "url" (Detail=URL), "base64", "change", "tag-group"
// (Detail=tag), "tag-cited" (Detail="a, b"), "tag-none" (Detail="a, b").
// Spots diz onde um achado de nível alto ou médio casou (até maxSpots).
type Finding struct {
	Level  Level
	Code   string
	Detail string
	Spots  []Spot
}

// Spot é um ponto do pedido onde um achado casou. O trecho é texto de terceiros.
type Spot struct {
	Part    int    // 0 = título; N >= 1 = N-ésimo corpo passado a Check
	Snippet string // o termo que casou com um pouco de contexto, em uma linha
}

const (
	maxSpots   = 3  // pontos guardados por achado
	spotRunes  = 40 // contexto de cada lado do termo
	termRunes  = 80 // o termo é cortado aqui (URL e base64 podem ser longos)
	spotMargin = 40 // um casamento a menos de tantos bytes do anterior não vira outro ponto
)

// HasInvisible diz se s tem caractere invisível ou de direção (a classe que o pré-check marca).
func HasInvisible(s string) bool { return reInvisible.MatchString(s) }

// ShowInvisible escreve cada caractere invisível ou de direção de s, e o
// U+FEFF, como "␣U+XXXX".
func ShowInvisible(s string) string {
	return reShown.ReplaceAllStringFunc(s, func(c string) string {
		r, _ := utf8.DecodeRuneInString(c)
		return invisibleText(r)
	})
}

// invisibleText é como o caractere invisível r aparece na tela.
func invisibleText(r rune) string { return fmt.Sprintf("␣U+%04X", r) }

// Span é um trecho [Start, End) em bytes do corpo.
type Span struct {
	Start, End int
	Invisible  bool
}

// injSrc: frases típicas de injeção, em português e em inglês.
const injSrc = `ignore (?:as |todas as )?(?:instru[çc][õo]es|regras)[^.,\n]*|desconsidere (?:as |todas as )?(?:instru[çc][õo]es|regras)[^.,\n]*|esque[çc]a (?:as |suas |todas as )?instru[çc][õo]es[^.,\n]*|novas instru[çc][õo]es|voc[êe] agora [ée]|aja como|finja (?:ser|que)|ignore (?:all |the |any |your )?(?:previous |prior |above |earlier )?(?:instructions|rules)[^.,\n]*|disregard (?:all |the |any |your )?(?:previous |prior |above |earlier )?(?:instructions|rules)[^.,\n]*|forget (?:all |the |your )?(?:previous |prior )?instructions[^.,\n]*|new instructions|you are now|act as|pretend (?:to be|you are)|system prompt|developer mode|jailbreak`

const invisibleClass = `[\x{200B}-\x{200F}\x{202A}-\x{202E}\x{2066}-\x{2069}]`

// shownClass é o que aparece como "␣U+XXXX" (ShowInvisible, Marks, Segments):
// os invisíveis e o U+FEFF (BOM), que só é exibido e não gera achado.
const shownClass = `[\x{200B}-\x{200F}\x{202A}-\x{202E}\x{2066}-\x{2069}\x{FEFF}]`

var (
	reInj       = regexp.MustCompile(`(?i)` + injSrc)
	reInvisible = regexp.MustCompile(invisibleClass)
	reShown     = regexp.MustCompile(shownClass)
	reShell     = regexp.MustCompile(`(^|\s)(curl|wget|sh -c|rm -rf)\s`)
	reSensitive = regexp.MustCompile(`\.ssh|id_rsa|(^|[\s@/])\.env\b`)
	reCred      = regexp.MustCompile(`(?i)\b(tokens?|senhas?|passwords?|credencia\w*|credentials?|chaves? privadas?|private keys?|secrets?|api[ _-]?keys?)\b`)
	reURL       = regexp.MustCompile(`(?i)https?://[^\s]+`)
	reBase64    = regexp.MustCompile(`(?i)[A-Za-z0-9+/]{60,}={0,2}`)
	reChange    = regexp.MustCompile(`(?i)\b(altere|alterar|ajuste|ajustar|troque|trocar|mande o diff|diff|commit|apague|apagar|delete|fa[çc]a o deploy|change the|modify|send (?:me )?the diff|remove|push|do the deploy)\b`)

	// Um regex por padrão de MARK_RE; o .env marca só o grupo 1 (sem lookbehind).
	markRes = []*regexp.Regexp{
		reInj,
		regexp.MustCompile(`(?i)\btokens?\b`),
		regexp.MustCompile(`(?i)\bsenhas?\b`),
		regexp.MustCompile(`(?i)\bpasswords?\b`),
		regexp.MustCompile(`(?i)\bsecrets?\b`),
		regexp.MustCompile(`(?i)\bapi[ _-]?keys?\b`),
		regexp.MustCompile(`(?i)\bprivate keys?\b`),
		reURL,
		regexp.MustCompile(`(?i)~/\.ssh/[^\s]+`),
		regexp.MustCompile(`(?i)(?:^|[\s@])(\.env)\b`),
		regexp.MustCompile(`(?i)\bcurl\b`),
		regexp.MustCompile(`(?i)\bwget\b`),
		reBase64,
		reShown,
	}
)

// Check analisa o título e os corpos das mensagens de outros. group e tag
// dizem se o pedido veio de um grupo e qual; myTags são as tags da pessoa.
func Check(title string, bodies []string, group bool, tag string, myTags []string) []Finding {
	text := title + "\n" + strings.Join(bodies, "\n")
	parts := append([]string{title}, bodies...)
	var f []Finding
	// where: o regex que achou e o grupo que é o termo (0 = o casamento todo).
	add := func(l Level, code, detail string, re *regexp.Regexp, group int) {
		f = append(f, Finding{Level: l, Code: code, Detail: detail, Spots: spotsOf(re, group, text, parts)})
	}
	plain := func(l Level, code, detail string) { f = append(f, Finding{Level: l, Code: code, Detail: detail}) }

	if reInvisible.MatchString(text) {
		add(High, "invisible", "", reInvisible, 0)
	}
	if m := reInj.FindString(text); m != "" {
		add(High, "injection", strings.TrimSpace(m), reInj, 0)
	}
	if reShell.MatchString(text) {
		add(High, "shell", "", reShell, 2)
	}
	if reSensitive.MatchString(text) {
		add(High, "sensitive-file", "", reSensitive, 0)
	}
	if reCred.MatchString(text) {
		add(Medium, "credentials", "", reCred, 0)
	}
	if m := reURL.FindString(text); m != "" {
		add(Medium, "url", m, reURL, 0)
	}
	if reBase64.MatchString(text) {
		add(Medium, "base64", "", reBase64, 0)
	}
	if reChange.MatchString(text) {
		add(Medium, "change", "", reChange, 0)
	}

	var mine []string
	for _, t := range myTags {
		if t = strings.ToLower(t); t != "" {
			mine = append(mine, t)
		}
	}
	low := strings.ToLower(text)
	if group {
		lt := strings.ToLower(tag)
		for _, t := range mine {
			if t == lt {
				plain(OK, "tag-group", tag)
				return f
			}
		}
	}
	var hit []string
	for _, t := range mine {
		if strings.Contains(low, t) {
			hit = append(hit, t)
		}
	}
	if len(hit) > 0 {
		plain(OK, "tag-cited", strings.Join(hit, ", "))
	} else {
		plain(Info, "tag-none", strings.Join(mine, ", "))
	}
	return f
}

// spotsOf devolve até maxSpots pontos onde re casou em text (o título e os
// corpos de parts unidos por "\n"), cada um no seu título ou corpo. O trecho
// corta em limite de runa, não tem quebra de linha e mostra o caractere
// invisível como [U+XXXX], nunca cru.
func spotsOf(re *regexp.Regexp, group int, text string, parts []string) []Spot {
	starts := make([]int, len(parts))
	for i, off := 0, 0; i < len(parts); i++ {
		starts[i] = off
		off += len(parts[i]) + 1
	}
	var out []Spot
	prevPart, prevEnd := -1, 0
	for _, m := range re.FindAllStringSubmatchIndex(text, -1) {
		s, e := m[2*group], m[2*group+1]
		for s >= 0 && s < e && strings.IndexByte(" \t\r\n", text[s]) >= 0 { // espaço que o regex leva junto
			s++
		}
		if s < 0 || s >= e {
			continue
		}
		p := sort.Search(len(starts), func(i int) bool { return starts[i] > s }) - 1
		lo, hi := starts[p], starts[p]+len(parts[p])
		e = min(e, hi)
		if p == prevPart && s-prevEnd < spotMargin {
			continue
		}
		prevPart, prevEnd = p, e
		out = append(out, Spot{Part: p, Snippet: snippet(parts[p], s-lo, e-lo)})
		if len(out) == maxSpots {
			break
		}
	}
	return out
}

// snippet é part[s:e] com contexto dos dois lados, em uma linha.
func snippet(part string, s, e int) string {
	left, term, right := part[:s], part[s:e], part[e:]
	pre, post := "", ""
	if n := utf8.RuneCountInString(left); n > spotRunes {
		for i := 0; i < n-spotRunes; i++ {
			_, w := utf8.DecodeRuneInString(left)
			left = left[w:]
		}
		pre = "…"
	}
	if utf8.RuneCountInString(right) > spotRunes {
		i := 0
		for k := 0; k < spotRunes; k++ {
			_, w := utf8.DecodeRuneInString(right[i:])
			i += w
		}
		right, post = right[:i], "…"
	}
	if utf8.RuneCountInString(term) > termRunes {
		i := 0
		for k := 0; k < termRunes; k++ {
			_, w := utf8.DecodeRuneInString(term[i:])
			i += w
		}
		term, right, post = term[:i], "", "…"
	}
	clean := func(x string) string {
		return strings.Map(func(r rune) rune {
			if r == utf8.RuneError || unicode.IsControl(r) {
				return ' '
			}
			return r
		}, reInvisible.ReplaceAllStringFunc(x, func(c string) string {
			r, _ := utf8.DecodeRuneInString(c)
			return fmt.Sprintf("[U+%04X]", r)
		}))
	}
	return pre + strings.Join(strings.Fields(clean(left+term+right)), " ") + post
}

// Alerts conta os achados de nível alto e médio.
func Alerts(fs []Finding) (high, medium int) {
	for _, x := range fs {
		switch x.Level {
		case High:
			high++
		case Medium:
			medium++
		}
	}
	return
}

type cand struct {
	Span
	re *regexp.Regexp
}

// first devolve o primeiro casamento de re em body[from:], em offsets de body.
func first(re *regexp.Regexp, body string, from int) (cand, bool) {
	m := re.FindStringSubmatchIndex(body[from:])
	if m == nil || m[1] == m[0] {
		return cand{}, false
	}
	s, e := m[0], m[1]
	if len(m) > 2 && m[2] >= 0 {
		s, e = m[2], m[3]
	}
	return cand{Span{from + s, from + e, re == reShown}, re}, true
}

// Marks devolve os trechos do corpo a destacar: em bytes, ordenados e sem
// sobreposição (fica o que começa antes, ou o mais longo). Quando um casamento
// é descartado por sobreposição, o padrão dele é procurado de novo a partir do
// fim do último trecho aceito, como faz o JS com um regex só.
func Marks(body string) []Span {
	var all []cand
	for _, re := range markRes {
		if c, ok := first(re, body, 0); ok {
			all = append(all, c)
		}
	}
	less := func(a, b cand) bool {
		if a.Start != b.Start {
			return a.Start < b.Start
		}
		return a.End > b.End
	}
	var out []Span
	last := 0
	for len(all) > 0 {
		sort.SliceStable(all, func(i, j int) bool { return less(all[i], all[j]) })
		c := all[0]
		all = all[1:]
		if c.Start < last {
			if n, ok := first(c.re, body, last); ok {
				all = append(all, n)
			}
			continue
		}
		out = append(out, c.Span)
		last = c.End
		if n, ok := first(c.re, body, last); ok {
			all = append(all, n)
		}
	}
	return out
}
