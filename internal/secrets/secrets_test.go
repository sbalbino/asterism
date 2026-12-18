package secrets

import (
	"reflect"
	"strings"
	"testing"
	"time"
)

// Os tokens falsos são montados por concatenação para não disparar a proteção
// de push do GitHub nem o gitleaks.
var cases = []struct {
	rule     string
	positive string
	negative string
}{
	{"private-key", "-----BEGIN RSA " + "PRIVATE KEY-----", "-----BEGIN PUBLIC KEY-----"},
	{"age-secret-key", "AGE-SECRET-" + "KEY-1" + strings.Repeat("Q", 58), "AGE-SECRET-" + "KEY-1" + strings.Repeat("Q", 10)},
	{"asterism-token", "as" + "t_" + strings.Repeat("a", 43), "as" + "t_" + strings.Repeat("a", 10)},
	{"aws-access-key", "AK" + "IA" + strings.Repeat("A", 16), "AK" + "IA" + strings.Repeat("A", 6)},
	{"github-token", "gh" + "p_" + strings.Repeat("a", 36), "gh" + "p_" + strings.Repeat("a", 10)},
	{"github-token", "github_" + "pat_" + strings.Repeat("a", 60), "github_" + "pat_" + strings.Repeat("a", 10)},
	{"gitlab-token", "glp" + "at-" + strings.Repeat("a", 20), "glp" + "at-abc"},
	{"slack-token", "xo" + "xb-" + strings.Repeat("1", 12), "xo" + "xb-12"},
	{"google-api-key", "AI" + "za" + strings.Repeat("a", 35), "AI" + "za" + strings.Repeat("a", 5)},
	{"stripe-key", "sk" + "_live_" + strings.Repeat("a", 16), "sk" + "_live_abc"},
	{"llm-api-key", "sk" + "-ant-" + strings.Repeat("a", 24), "sk" + "-short"},
	{"jwt", "ey" + "J" + strings.Repeat("a", 12) + ".ey" + "J" + strings.Repeat("b", 12) + "." + strings.Repeat("c", 12), "eyJabc.eyJabc.abc"},
	{"url-credentials", "https://user:" + "hunter2pw@host/db", "https://example.com/path"},
	{"generic-secret", "pass" + "word = " + "\"correct-horse\"", "password = short"},
}

func TestRules(t *testing.T) {
	for _, c := range cases {
		t.Run(c.rule, func(t *testing.T) {
			fs := Scan("antes " + c.positive + " depois")
			found := false
			for _, f := range fs {
				if f.Rule == c.rule {
					found = true
				}
			}
			if !found {
				t.Errorf("positivo não achado: %+v", fs)
			}
			if fs := Scan("antes " + c.negative + " depois"); len(fs) != 0 {
				t.Errorf("negativo marcado: %+v", fs)
			}
		})
	}
}

func TestGroupSpanAndLine(t *testing.T) {
	text := "linha um\nurl: https://bob:" + "s3cretpw@host\n"
	fs := Scan(text)
	if len(fs) != 1 {
		t.Fatalf("achados: %+v", fs)
	}
	f := fs[0]
	if f.Rule != "url-credentials" || f.Match != "s3cretpw" || f.Line != 2 || text[f.Start:f.End] != f.Match {
		t.Errorf("achado: %+v", f)
	}
}

func TestOrderedNoOverlap(t *testing.T) {
	tok := "gh" + "p_" + strings.Repeat("a", 36)
	text := "token: " + tok + "\nok\n" + "AK" + "IA" + strings.Repeat("A", 16)
	fs := Scan(text)
	if len(fs) != 2 {
		t.Fatalf("achados: %+v", fs)
	}
	if fs[0].Start >= fs[1].Start || fs[0].End > fs[1].Start {
		t.Errorf("ordem/sobreposição: %+v", fs)
	}
	if fs[0].Match != tok {
		t.Errorf("devia ficar o token inteiro: %+v", fs[0])
	}
}

func TestRedact(t *testing.T) {
	tok := "gh" + "p_" + strings.Repeat("a", 36)
	text := "a " + tok + " b"
	got := Redact(text, Scan(text))
	if got != "a [REDACTED] b" {
		t.Errorf("got %q", got)
	}
	if Redact("limpo", nil) != "limpo" {
		t.Error("sem achados deve devolver o texto")
	}
}

func TestMask(t *testing.T) {
	if got := Mask("abcd1234567890wxyz"); got != "abcd…wxyz" {
		t.Errorf("got %q", got)
	}
	if got := Mask("curto"); got != "****" {
		t.Errorf("got %q", got)
	}
}

func TestPrivateKeyBlock(t *testing.T) {
	begin := "-----BEGIN OPENSSH " + "PRIVATE KEY-----"
	end := "-----END OPENSSH " + "PRIVATE KEY-----"
	text := "antes\n" + begin + "\nAAAAbase64\nBBBB\n" + end + "\ndepois"
	if got := Redact(text, Scan(text)); got != "antes\n[REDACTED]\ndepois" {
		t.Errorf("got %q", got)
	}
	text = "x\n" + begin + "\nsem fim"
	if got := Redact(text, Scan(text)); got != "x\n[REDACTED]\nsem fim" {
		t.Errorf("sem END: %q", got)
	}
}

// matches devolve "regra=trecho" de cada achado de Scan.
func matches(text string) []string {
	var out []string
	for _, f := range Scan(text) {
		out = append(out, f.Rule+"="+f.Match)
	}
	return out
}

func TestLocalData(t *testing.T) {
	for _, c := range []struct {
		name, text string
		want       []string // "regra=trecho"; nil quando nada deve ser marcado
	}{
		{"home linux", "veja /home/fulano/projeto/a.go agora", []string{"local-path=/home/fulano/projeto/a.go"}},
		{"home mac", "em /Users/fulano/Documents/x", []string{"local-path=/Users/fulano/Documents/x"}},
		{"root", "rodei /root/bin/tool", []string{"local-path=/root/bin/tool"}},
		{"windows", `abri C:\Users\fulano\Desktop\x.txt`, []string{`local-path=C:\Users\fulano\Desktop\x.txt`}},
		{"til", "edite ~/projetos/x", []string{"local-path=~/projetos/x"}},
		{"para na crase", "rode `/home/fulano/bin/x` e", []string{"local-path=/home/fulano/bin/x"}},
		{"sem a pontuação final", "está em /home/fulano/x.", []string{"local-path=/home/fulano/x"}},
		{"depois de dois-pontos", "PATH=/usr/bin:/home/fulano/bin", []string{"local-path=/home/fulano/bin"}},
		{"kubeconfig em qualquer lugar", "use /srv/ci/kubeconfig.yaml", []string{"sensitive-file=/srv/ci/kubeconfig.yaml"}},
		{"kube config", "veja .kube/config", []string{"sensitive-file=.kube/config"}},
		{"env", "leia ./app/.env", []string{"sensitive-file=./app/.env"}},
		{"env de produção", "leia deploy/.env.production", []string{"sensitive-file=deploy/.env.production"}},
		{"chave ssh", "copie /srv/id_ed25519", []string{"sensitive-file=/srv/id_ed25519"}},
		{"dir .ssh", "veja /srv/.ssh/known_hosts", []string{"sensitive-file=/srv/.ssh/known_hosts"}},
		{"credentials", "em cfg/credentials.json", []string{"sensitive-file=cfg/credentials.json"}},
		{"netrc", "em /srv/.netrc", []string{"sensitive-file=/srv/.netrc"}},
		{"pgpass", "em /srv/.pgpass", []string{"sensitive-file=/srv/.pgpass"}},
		{"pem", "em certs/tls.pem", []string{"sensitive-file=certs/tls.pem"}},
		{"key", "em certs/tls.key", []string{"sensitive-file=certs/tls.key"}},
		{"identity", "em /srv/app/identity.json", []string{"sensitive-file=/srv/app/identity.json"}},
		{"KUBECONFIG sem barra", "export KUBECONFIG=infra.yaml", []string{"sensitive-file=infra.yaml"}},
		{"windows sensível", `C:\ci\.kube\config`, []string{`sensitive-file=C:\ci\.kube\config`}},
		{"home com arquivo sensível fica com o rótulo específico", "/home/fulano/.kube/config", []string{"sensitive-file=/home/fulano/.kube/config"}},
		{"file url", "abra file:///home/fulano/proj/a.go", []string{"local-path=file:///home/fulano/proj/a.go"}},
		{"file url qualquer", "abra file:///srv/app/a.go", []string{"local-path=file:///srv/app/a.go"}},
		{"file url sensível", "abra file:///home/fulano/.kube/config", []string{"sensitive-file=file:///home/fulano/.kube/config"}},
		{"vscode url", "abra vscode://file/home/fulano/proj/a.go:10:2", []string{"local-path=vscode://file/home/fulano/proj/a.go:10:2"}},
		{"vscode url sensível", "abra vscode://file/srv/.env", []string{"sensitive-file=vscode://file/srv/.env"}},
		{"windows com barra escapada", `{"p": "C:\\Users\\fulano\\proj"}`, []string{`local-path=C:\\Users\\fulano\\proj`}},
		{"windows com barra normal", "C:/Users/fulano/proj", []string{"local-path=C:/Users/fulano/proj"}},
		{"wsl", "abra /mnt/c/Users/fulano/proj", []string{"local-path=/mnt/c/Users/fulano/proj"}},
		{"$HOME", "rode $HOME/bin/x", []string{"local-path=$HOME/bin/x"}},
		{"${HOME}", "rode ${HOME}/bin/x", []string{"local-path=${HOME}/bin/x"}},
		{"USERPROFILE", `abra %USERPROFILE%\proj`, []string{`local-path=%USERPROFILE%\proj`}},
		{"flag --kubeconfig com espaço", "kubectl --kubeconfig infra.yaml get pods", []string{"sensitive-file=infra.yaml"}},
		{"flag --kubeconfig com igual", "kubectl --kubeconfig=/tmp/x get pods", []string{"sensitive-file=/tmp/x"}},
		{"flag --kubeconfig entre aspas", `kubectl --kubeconfig "/tmp/x" get`, []string{"sensitive-file=/tmp/x"}},
		{"aws credentials", "veja ~/.aws/credentials", []string{"sensitive-file=~/.aws/credentials"}},
		{"docker config", "veja /srv/.docker/config.json", []string{"sensitive-file=/srv/.docker/config.json"}},

		{"flag --kubeconfig em prosa", "use a flag --kubeconfig para apontar o arquivo", nil},
		{"flag --kubeconfig e KUBECONFIG em prosa", "passe --kubeconfig ou defina KUBECONFIG", nil},
		{"flag --kubeconfig em tabela", "| --kubeconfig | caminho |", nil},
		{"flag --kubeconfig e quebra de linha", "use --kubeconfig\n/tmp/x depois", nil},
		{"flag --kubeconfig sem valor", "kubectl --kubeconfig --context x", nil},
		{"credentials fora do .aws", "veja docs/credentials", nil},
		{"config.json fora do .docker", "veja app/config.json", nil},
		{"url http com file no caminho", "https://example.com/file/home/x", nil},
		{"env.example", "copie .env.example para .env", nil},
		{"env.example em caminho", "copie app/.env.example", nil},
		{"palavra kubeconfig", "use o kubeconfig do cluster de infra", nil},
		{"kubeconfig com ponto final", "preciso do kubeconfig.", nil},
		{"KUBECONFIG sem valor", "defina KUBECONFIG antes", nil},
		{"env solto", "coloque no .env", nil},
		{"chave pública", "veja ssh/id_ed25519.pub", nil},
		{"arquivo parecido", "veja src/monkey.go e docs/keys.md", nil},
		{"url com home", "https://example.com/home/fulano/x", nil},
		{"url com .env", "https://example.com/org/repo/blob/main/.env", nil},
		{"caminho de projeto", "veja internal/core/core.go e /etc/hosts", nil},
		{"home sem usuário", "o diretório /home e /root", nil},
		{"til sozinho", "cerca de ~5 itens, ~/", nil},
	} {
		t.Run(c.name, func(t *testing.T) {
			if got := matches(c.text); !reflect.DeepEqual(got, c.want) {
				t.Errorf("Scan(%q) = %q, quero %q", c.text, got, c.want)
			}
		})
	}
}

// Texto do incidente (anonimizado): a resposta de um agente com o caminho do
// kubeconfig, do workspace e comandos com binários locais.
func TestLocalDataIncident(t *testing.T) {
	text := "O kubeconfig do cluster de infra está em\n" +
		"/home/fulano/.config/Freelens/kubeconfigs/0b9a7c1e-4d2f-4c55-9a1e-6f3d2b8e7a10\n" +
		"Workspace: /home/fulano/trabalho/empresa/projetos/app\n" +
		"export KUBECONFIG=/home/fulano/.config/Freelens/kubeconfigs/0b9a7c1e-4d2f-4c55-9a1e-6f3d2b8e7a10\n" +
		"/home/fulano/.local/bin/kubectl get pods -n app\n"
	fs := Scan(text)
	if len(fs) != 4 {
		t.Fatalf("achados: %+v", fs)
	}
	for i, f := range fs {
		if text[f.Start:f.End] != f.Match || !strings.HasPrefix(f.Match, "/home/fulano/") || strings.ContainsAny(f.Match, " \n") {
			t.Errorf("achado %d: %+v", i, f)
		}
		if i > 0 && f.Start < fs[i-1].End {
			t.Errorf("sobreposição: %+v e %+v", fs[i-1], f)
		}
	}
	if fs[0].Rule != "sensitive-file" || fs[1].Rule != "local-path" || fs[2].Rule != "sensitive-file" || fs[3].Rule != "local-path" {
		t.Errorf("regras: %+v", fs)
	}
	if fs[3].Line != 5 || fs[1].Line != 3 {
		t.Errorf("linhas: %+v", fs)
	}
	if got := Redact(text, fs); strings.Contains(got, "fulano") || strings.Count(got, "[REDACTED]") != 4 {
		t.Errorf("Redact: %q", got)
	}
}

// Um texto de 500 KB com 5 mil caminhos (e o resto prosa com "/" e ".") tem de
// ser varrido em tempo linear. O tempo absoluto depende da máquina e da carga,
// então o teste compara o Scan do texto inteiro com o de um quinto dele, medidos
// aqui mesmo, alternados (o menor de três de cada): linear dá cerca de 5x,
// quadrático 25x, e o limite é 12x. Um teto absoluto folgado (10 s) só pega o
// backtracking catastrófico.
func TestScanSpeed(t *testing.T) {
	if raceOn {
		t.Skip("tempo não vale sob -race")
	}
	var b strings.Builder
	for i := 0; b.Len() < 500_000; i++ {
		// literais comuns em código ligam o pré-filtro do sensitive-file (a regra mais cara)
		b.WriteString("Texto comum de resposta, com palavras e/ou barras, user_id_fk e .env sem nada de especial aqui.\n")
		b.WriteString("Veja /home/fulano/projeto/arquivo.go e ~/bin/x agora.\n")
	}
	text := b.String()
	small := text[:strings.LastIndex(text[:len(text)/5], "\n")+1]
	Scan(small) // aquece (regex e pré-filtros preguiçosos)
	// As medidas se alternam, para que uma rajada de carga pese nas duas.
	dSmall, dFull, n := time.Hour, time.Hour, 0
	for i := 0; i < 3; i++ {
		start := time.Now()
		Scan(small)
		dSmall = min(dSmall, time.Since(start))
		start = time.Now()
		n = len(Scan(text))
		dFull = min(dFull, time.Since(start))
	}
	if dFull > 10*time.Second {
		t.Errorf("Scan de %d bytes levou %v", len(text), dFull)
	}
	if ratio := float64(dFull) / float64(max(dSmall, time.Millisecond)); ratio > 12 {
		t.Errorf("Scan não é linear: %d bytes em %v, %d bytes em %v (%.1fx para 5x o texto)", len(small), dSmall, len(text), dFull, ratio)
	}
	if n < 5000 {
		t.Errorf("achados: %d", n)
	}
}

// O pré-filtro das regras não pode esconder casamentos com outra caixa.
func TestPrefilterFold(t *testing.T) {
	for _, text := range []string{`PASSWORD: "correct-horse"`, `abra %userprofile%\proj`, "abra c:/users/fulano/x", "veja ~/.SSH/known_hosts"} {
		if len(Scan(text)) != 1 {
			t.Errorf("Scan(%q) = %+v", text, Scan(text))
		}
	}
}
