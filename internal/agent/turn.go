package agent

// Turn is one user message in one Claude session.
type Turn struct {
	Message    string
	SessionID  string
	Resume     bool
	SessionDir string
	SkillDirs  []string
	// Emit receives incremental events while the turn runs. It may be nil.
	Emit func(Event)
}

// Step is one tool call inside a turn, in the order Claude ran it.
type Step struct {
	ID      string
	Name    string
	Args    any
	Output  string
	IsError bool
}

// Reply is the text Claude produced for this turn.
type Reply struct {
	Text      string
	Thinking  string
	SessionID string
	Steps     []Step
}
