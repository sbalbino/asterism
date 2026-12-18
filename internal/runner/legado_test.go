package runner

// Args e EvalArgs são as listas fixas que o runner montava antes de o comando
// virar configurável. Ficam aqui, congeladas, como o oráculo da compatibilidade:
// um perfil sem run/eval tem de resolver para exatamente estes argv.

// Args é a lista exata da D7, mais o nome da sessão (-n). O prompt não entra
// aqui: vai pelo stdin.
func Args(name, settingsPath, systemPrompt string) []string {
	return []string{
		"-p", "-n", name,
		"--permission-mode", "default",
		"--tools", "Read,Grep,Glob",
		"--strict-mcp-config",
		"--settings", settingsPath,
		"--append-system-prompt", systemPrompt,
	}
}

// EvalArgs são os argumentos do avaliador: sem nenhuma ferramenta (`--tools ""`).
func EvalArgs(model, settingsPath, systemPrompt string) []string {
	a := []string{"-p", "--tools", "", "--permission-mode", "default", "--strict-mcp-config",
		"--settings", settingsPath, "--append-system-prompt", systemPrompt}
	if model != "" {
		a = append(a, "--model", model)
	}
	return a
}
