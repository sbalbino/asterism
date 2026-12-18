package home

// Profile is profile.json: how to run the local agent.
type Profile struct {
	Workdir        string `json:"workdir"`
	Command        string `json:"command"`
	Guidance       string `json:"guidance"`
	TimeoutMinutes int    `json:"timeoutMinutes"`
	// EvalModel: "" = haiku, "same" = no --model flag, otherwise the model name.
	EvalModel string `json:"evalModel,omitempty"`
	// DefaultMode: "" = manual.
	DefaultMode string `json:"defaultMode,omitempty"`
	// SoundOff and DesktopOff turn off the notice chime and the system
	// notifications. The zero value means on, so existing profiles keep both.
	SoundOff   bool `json:"soundOff,omitempty"`
	DesktopOff bool `json:"desktopOff,omitempty"`
	// WebPort is the port of the web interface (asterism app) on 127.0.0.1;
	// 0 means the default (27471). The --port flag wins over it.
	WebPort int `json:"web_port,omitempty"`
	// Eval and Run configure the command of the evaluator and of the run. Nil
	// (a profile that predates them) means the claude preset, driven by
	// Command, EvalModel and TimeoutMinutes above.
	Eval *CommandSpec `json:"eval,omitempty"`
	Run  *CommandSpec `json:"run,omitempty"`
}

// CommandSpec is how one of the two agent commands is built. The runner package
// resolves it (placeholders, defaults, validation).
type CommandSpec struct {
	Preset  string            `json:"preset,omitempty"`  // "claude", "codex" or "" (custom, or claude when Argv is empty)
	Argv    []string          `json:"argv,omitempty"`    // argv[0] is the binary; no shell. Empty: the preset's
	Input   string            `json:"input,omitempty"`   // "stdin" (default), "file" or "arg"
	Workdir string            `json:"workdir,omitempty"` // run: Profile.Workdir; eval: <home>/run/eval
	Session string            `json:"session,omitempty"` // template of {session}
	Model   string            `json:"model,omitempty"`   // value of {model}
	Env     map[string]string `json:"env,omitempty"`     // added to the inherited environment

	TimeoutMinutes int `json:"timeoutMinutes,omitempty"`
}

// LoadProfile returns an empty profile when the file does not exist.
func (h Home) LoadProfile() (Profile, error) {
	var p Profile
	if err := h.readJSON(&p, "profile.json"); err != nil && !isNotExist(err) {
		return Profile{}, err
	}
	return p, nil
}

func (h Home) SaveProfile(p Profile) error { return h.writeJSON(p, "profile.json") }
