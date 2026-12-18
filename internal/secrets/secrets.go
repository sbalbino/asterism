// Package secrets marca segredos prováveis e dados locais da máquina (caminhos
// de home, arquivos de credencial) num texto (o rascunho de resposta) antes de
// ele sair da máquina. Os padrões de token foram adaptados das regras do
// gitleaks (MIT, https://github.com/gitleaks/gitleaks); aqui são só regex da
// biblioteca padrão, sem detecção por entropia.
package secrets

import (
	"regexp"
	"sort"
	"strings"
)

// Finding é um trecho do texto que parece um segredo ou um dado local.
type Finding struct {
	Rule       string
	Line       int // 1-based
	Start, End int // bytes no texto
	Match      string
}

type rule struct {
	name  string
	re    *regexp.Regexp
	group int                     // 0 marca o casamento todo; N marca só o grupo N
	keep  func(match string) bool // se não nil, descarta o achado quando devolve false
	// need é um pré-filtro barato: a regra só roda se o texto tiver algum
	// destes trechos (em minúsculas, comparados com o texto em minúsculas,
	// quando fold). Todo casamento da regra tem de conter um deles.
	need []string
	fold bool
}

func r(name, expr string, group int, need ...string) rule {
	return rule{name: name, re: regexp.MustCompile(expr), group: group, need: need}
}

// ri é r para regras que casam sem distinguir maiúsculas.
func ri(name, expr string, group int, need ...string) rule {
	ru := r(name, expr, group, need...)
	ru.fold = true
	return ru
}

func (ru rule) applies(text, lower string) bool {
	if len(ru.need) == 0 {
		return true
	}
	if ru.fold {
		text = lower
	}
	for _, n := range ru.need {
		if strings.Contains(text, n) {
			return true
		}
	}
	return false
}

// Caracteres que encerram um caminho: espaço, crase e aspas. O caminho também
// não termina em pontuação de frase.
const (
	pathStop = "\\s`\"'"
	pathBody = "[^" + pathStop + "]*[^" + pathStop + ".,;:)]"
	// Antes de um caminho de home não pode vir parte de outro caminho ou URL
	// ("host/home/x"); o grupo 1 é o caminho.
	pathLead = `(?:^|[^\w./~])`
	// Caracteres de um pedaço de texto que pode ser um caminho.
	tokStop = pathStop + `=,;()<>\[\]{}`
	// Início de caminho de home: Linux, macOS, WSL, Windows (com a barra
	// invertida escapada em JSON ou código), ~, $HOME e %USERPROFILE%.
	homePrefix = `/home/|/Users/|/root/|/mnt/[a-z]/Users/|~/|\$HOME/|\$\{HOME\}/|(?i:%USERPROFILE%[\\/]+|[A-Z]:[\\/]+Users[\\/]+)`
	// valor de KUBECONFIG ou --kubeconfig (grupo 1)
	kubeValue = `([^\s` + "`" + `"'-](?:[^` + pathStop + `]*[^` + pathStop + `.,;:)])?)`
	// URL que aponta para um arquivo da máquina.
	fileURL = `(?:file://|vscode://file)/` + pathBody
)

// pathToken casa um pedaço de texto com "/" ou "\" dentro (um possível
// caminho, sem o ponto ou os dois-pontos finais); sensitiveFile decide se
// algum componente dele é um arquivo de credencial.
var pathToken = rule{
	name: "sensitive-file",
	re:   regexp.MustCompile(`[^` + tokStop + `]*[/\\](?:[^` + tokStop + `]*[^` + tokStop + `.:])?`),
	keep: sensitiveFile,
	// qualquer componente sensível (ver hasSensitiveSegment) contém um destes
	need: []string{"kubeconfig", ".kube", ".ssh", "id_", ".env", "credentials.json", "identity.json",
		".netrc", ".pgpass", ".pem", ".key", ".aws", ".docker"},
	fold: true,
}

var sensitiveSegment = regexp.MustCompile(`^(?:.*[._-])?kubeconfigs?(?:[._-].*)?$|^\.kube$|^\.ssh$|^id_(?:rsa|ed25519|ecdsa|dsa)$|` +
	`^(?:credentials|identity)\.json$|^\.netrc$|^\.pgpass$|\.(?:pem|key)$`)

// sensitiveFile diz se o trecho é um caminho (com separador, fora de URL) que
// passa por um arquivo de credencial.
func sensitiveFile(tok string) bool {
	return !strings.Contains(tok, "://") && hasSensitiveSegment(tok)
}

// pathLike diz se o valor de uma flag parece um caminho de arquivo.
func pathLike(v string) bool {
	return strings.ContainsAny(v, `/\`) || strings.HasSuffix(v, ".yaml") || strings.HasSuffix(v, ".yml") || strings.HasSuffix(v, "config")
}

// sensitiveURL é o mesmo para uma URL file: ou vscode:.
func sensitiveURL(tok string) bool {
	_, path, _ := strings.Cut(tok, "://")
	return hasSensitiveSegment(path)
}

// hasSensitiveSegment diz se algum componente do caminho é um arquivo de
// credencial. ".env.example" e afins não contam.
func hasSensitiveSegment(tok string) bool {
	prev := ""
	for _, seg := range strings.FieldsFunc(strings.ToLower(tok), func(c rune) bool { return c == '/' || c == '\\' }) {
		switch {
		case seg == ".env":
			return true
		case strings.HasPrefix(seg, ".env."):
			switch seg[len(".env."):] {
			case "example", "sample", "template", "dist":
			default:
				return true
			}
		case sensitiveSegment.MatchString(seg),
			prev == ".aws" && seg == "credentials",
			prev == ".docker" && seg == "config.json":
			return true
		}
		prev = seg
	}
	return false
}

var rules = []rule{
	// bloco inteiro até o END; sem END, só a linha BEGIN
	r("private-key", `(?s)-----BEGIN [A-Z0-9 ]*PRIVATE KEY-----(?:.*?-----END [A-Z0-9 ]*PRIVATE KEY-----)?`, 0, "-----BEGIN"),
	r("age-secret-key", `AGE-SECRET-KEY-1[0-9A-Z]{58}`, 0, "AGE-SECRET-KEY-1"),
	r("asterism-token", `ast_[A-Za-z0-9_-]{43}`, 0, "ast_"),
	r("aws-access-key", `\b(?:AKIA|ASIA|ABIA|ACCA)[0-9A-Z]{16}\b`, 0, "AKIA", "ASIA", "ABIA", "ACCA"),
	r("github-token", `\bgh[pousr]_[0-9A-Za-z]{36,}\b`, 0, "ghp_", "gho_", "ghu_", "ghs_", "ghr_"),
	r("github-token", `\bgithub_pat_[0-9A-Za-z_]{60,}`, 0, "github_pat_"),
	r("gitlab-token", `\bglpat-[0-9A-Za-z_-]{20,}`, 0, "glpat-"),
	r("slack-token", `\bxox[abprs]-[0-9A-Za-z-]{10,}`, 0, "xox"),
	r("google-api-key", `\bAIza[0-9A-Za-z_-]{35}`, 0, "AIza"),
	r("stripe-key", `\b[rs]k_(?:live|test)_[0-9A-Za-z]{16,}`, 0, "k_live_", "k_test_"),
	r("llm-api-key", `\bsk-(?:ant-|proj-)?[A-Za-z0-9_-]{20,}`, 0, "sk-"),
	r("jwt", `\beyJ[A-Za-z0-9_-]{10,}\.eyJ[A-Za-z0-9_-]{10,}\.[A-Za-z0-9_-]{10,}`, 0, "eyJ"),
	r("url-credentials", `[a-z][a-z0-9+.-]*://[^\s:/@]+:([^\s@/]+)@`, 1, "://"),
	ri("generic-secret", `(?i)\b(?:password|passwd|pwd|secret|token|api[_-]?key|access[_-]?key|client[_-]?secret)\b["']?\s*[:=]\s*["']?([^\s"']{8,})`, 1,
		"password", "passwd", "pwd", "secret", "token", "api", "access"),
	// dados locais; sensitive-file vem antes de local-path para ficar com o
	// rótulo mais específico quando os dois casam o mesmo trecho
	// com "=" qualquer valor conta; com espaço só um valor com cara de caminho
	r("sensitive-file", `(?:\bKUBECONFIG\s*=|--kubeconfig=)\s*["']?`+kubeValue, 1, "KUBECONFIG", "--kubeconfig="),
	{name: "sensitive-file", re: regexp.MustCompile(`--kubeconfig[ \t]+["']?` + kubeValue), group: 1, keep: pathLike, need: []string{"--kubeconfig"}},
	{name: "sensitive-file", re: regexp.MustCompile(fileURL), keep: sensitiveURL, need: []string{"file://", "vscode://file"}},
	pathToken,
	r("local-path", fileURL, 0, "file://", "vscode://file"),
	ri("local-path", pathLead+`((?:`+homePrefix+`)`+pathBody+`)`, 1,
		"/home/", "/root/", "/mnt/", "users", "~/", "$home", "${home}", "%userprofile%"),
}

// Scan devolve os achados ordenados por Start. Quando dois se sobrepõem, fica
// o que começa antes (ou o mais longo, se começam juntos).
func Scan(text string) []Finding {
	var all []Finding
	lower := strings.ToLower(text)
	for _, ru := range rules {
		if !ru.applies(text, lower) {
			continue
		}
		for _, m := range ru.re.FindAllStringSubmatchIndex(text, -1) {
			s, e := m[2*ru.group], m[2*ru.group+1]
			if s < 0 || e <= s || (ru.keep != nil && !ru.keep(text[s:e])) {
				continue
			}
			all = append(all, Finding{Rule: ru.name, Start: s, End: e, Match: text[s:e]})
		}
	}
	sort.SliceStable(all, func(i, j int) bool {
		if all[i].Start != all[j].Start {
			return all[i].Start < all[j].Start
		}
		return all[i].End > all[j].End
	})
	var out []Finding
	end, line, from := 0, 1, 0 // linha de text[from]
	for _, f := range all {
		if len(out) > 0 && f.Start < end {
			continue
		}
		line += strings.Count(text[from:f.Start], "\n")
		from = f.Start
		f.Line = line
		out = append(out, f)
		end = f.End
	}
	return out
}

// Redact troca cada achado por "[REDACTED]". Os achados devem vir de Scan do
// mesmo texto; os que não cabem nele ou se sobrepõem ao anterior são ignorados.
func Redact(text string, fs []Finding) string {
	var b strings.Builder
	pos := 0
	for _, f := range fs {
		if f.Start < pos || f.End > len(text) || f.End <= f.Start {
			continue
		}
		b.WriteString(text[pos:f.Start])
		b.WriteString("[REDACTED]")
		pos = f.End
	}
	b.WriteString(text[pos:])
	return b.String()
}

// Mask mostra só as pontas ("abcd…wxyz"; segredos curtos viram "****").
func Mask(s string) string {
	rs := []rune(s)
	if len(rs) <= 12 {
		return "****"
	}
	return string(rs[:4]) + "…" + string(rs[len(rs)-4:])
}
