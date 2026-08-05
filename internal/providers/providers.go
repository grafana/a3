package providers

// Request is the provider-neutral input needed to build a CLI command.
type Request struct {
	// CommandPath overrides the provider's default executable resolution.
	CommandPath string
	// Prompt is the initial provider prompt when the CLI accepts it as an argument.
	Prompt string
	// Workdir is the provider process working directory.
	Workdir string
	// Continuation is this provider's native session or thread ID.
	Continuation string
	// ExtraArgs are provider-native arguments appended after managed arguments.
	ExtraArgs []string
	// Env contains KEY=value additions for the provider process.
	Env []string
	// Interactions reports whether the managed provider transport should relay
	// provider-initiated requests instead of denying them automatically.
	Interactions bool
}

// CommandSpec is the process command built by a provider package.
type CommandSpec struct {
	// Path is the provider executable.
	Path string
	// Args excludes argv[0].
	Args []string
	// Env contains KEY=value process environment additions.
	Env []string
	// Workdir is the provider process working directory.
	Workdir string
}
