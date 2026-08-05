package a3

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// ProcessInfo is the durable state snapshot a3 writes for a running or completed
// process.
//
// The CLI reads these records for `a3 ps` and `a3 kill`. Prompt and
// OutputLogDir are intentionally omitted from JSON so state files do not store
// prompt content or local logging policy.
type ProcessInfo struct {
	// ID is the durable process identifier.
	//
	// Process IDs look like a3-process-YYYYMMDDTHHMMSS-xxxxxxxxxxxx, where the
	// timestamp is UTC and the suffix is 12 lowercase hex characters.
	ID string `json:"id"`
	// Name is the optional task name supplied in Request.
	Name string `json:"name,omitempty"`
	// Provider is the provider used by the process.
	Provider Provider `json:"provider"`
	// ModelName is the explicitly selected provider model when known.
	ModelName string `json:"model_name,omitempty"`
	// Prompt is available to in-process handlers but is never persisted.
	Prompt string `json:"-"`
	// Workdir is the provider process working directory.
	Workdir string `json:"workdir"`
	// OutputLogDir is available to handlers but is never persisted.
	OutputLogDir string `json:"-"`
	// CommandPath is the executable path used for the provider process.
	CommandPath string `json:"command_path,omitempty"`
	// CommandArgCount is the number of provider arguments without storing them.
	CommandArgCount int `json:"command_arg_count,omitempty"`
	// StartedAt is when the process first entered state.
	StartedAt time.Time `json:"started_at"`
	// UpdatedAt is when this state snapshot was last written.
	UpdatedAt time.Time `json:"updated_at"`
	// PID is the provider process ID.
	PID int `json:"pid"`
	// PGID is the provider process group ID used by SignalProcess.
	PGID int `json:"pgid"`
	// Status is the persisted lifecycle status, such as running or exited.
	Status string `json:"status"`
	// Conversation is the provider continuation state recorded for the process.
	Conversation ConversationID `json:"conversation"`
}

// ListProcesses reads persisted process state from stateDir.
//
// Empty stateDir uses the default user state directory. Missing state
// directories are treated as an empty process list.
func ListProcesses(stateDir string) ([]ProcessInfo, error) {
	if stateDir == "" {
		stateDir = defaultStateDir()
	}
	entries, err := os.ReadDir(stateDir)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	out := make([]ProcessInfo, 0, len(entries))
	for _, entry := range entries {
		if entry.IsDir() || filepath.Ext(entry.Name()) != ".json" {
			continue
		}
		b, err := os.ReadFile(filepath.Join(stateDir, entry.Name()))
		if err != nil {
			return nil, err
		}
		var info ProcessInfo
		if err := json.Unmarshal(b, &info); err != nil {
			return nil, err
		}
		out = append(out, info)
	}
	return out, nil
}

// SignalProcess sends a graceful or forceful signal to a persisted process by ID.
//
// When hard is false it signals the process group gracefully. When hard is true
// it kills the process group. os.ErrNotExist is returned when id is unknown.
func SignalProcess(stateDir, id string, hard bool) error {
	processes, err := ListProcesses(stateDir)
	if err != nil {
		return err
	}
	for _, process := range processes {
		if process.ID != id {
			continue
		}
		if process.PGID <= 0 {
			return errors.New("process has no process group")
		}
		if hard {
			return killProcessGroup(process.PGID)
		}
		return signalProcessGroup(process.PGID)
	}
	return os.ErrNotExist
}

func writeProcessState(stateDir string, r *Process, status string) error {
	if stateDir == "" {
		stateDir = defaultStateDir()
	}
	if err := os.MkdirAll(stateDir, 0o755); err != nil {
		return err
	}
	now := time.Now()
	started := now
	path := filepath.Join(stateDir, r.id+".json")
	if b, err := os.ReadFile(path); err == nil {
		var existing ProcessInfo
		if json.Unmarshal(b, &existing) == nil && !existing.StartedAt.IsZero() {
			started = existing.StartedAt
		}
	}
	info := ProcessInfo{
		ID:              r.id,
		Name:            r.req.Name,
		Provider:        r.req.Provider,
		ModelName:       r.modelName(),
		Workdir:         r.spec.Workdir,
		CommandPath:     r.spec.Path,
		CommandArgCount: len(r.spec.Args),
		StartedAt:       started,
		UpdatedAt:       now,
		PID:             r.pid(),
		PGID:            r.pgid(),
		Status:          status,
		Conversation:    r.stateConversation(),
	}
	b, err := json.MarshalIndent(info, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, b, 0o644)
}

func (r *Process) stateConversation() ConversationID {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.result.Conversation
}

func (r *Process) modelName() string {
	if r.req.Model != "" {
		return r.req.Model
	}
	return explicitModelNameFromArgs(r.req.ExtraArgs)
}

func explicitModelNameFromArgs(args []string) string {
	skipNext := false
	for i, arg := range args {
		if skipNext {
			skipNext = false
			continue
		}
		if arg == "--model" {
			if i+1 >= len(args) {
				return ""
			}
			value := args[i+1]
			if value == "" || strings.HasPrefix(value, "-") {
				continue
			}
			return value
		}
		if strings.HasPrefix(arg, "--model=") {
			return strings.TrimPrefix(arg, "--model=")
		}
		if argConsumesValue(arg) {
			skipNext = true
		}
	}
	return ""
}

func argConsumesValue(arg string) bool {
	switch arg {
	case "-p", "--prompt", "--resume", "--session":
		return true
	default:
		return false
	}
}

func defaultStateDir() string {
	if v := os.Getenv("A3_STATE_DIR"); v != "" {
		return v
	}
	if v := os.Getenv("XDG_STATE_HOME"); v != "" {
		return filepath.Join(v, "a3")
	}
	home, err := os.UserHomeDir()
	if err == nil && home != "" {
		return filepath.Join(home, ".local", "state", "a3")
	}
	return filepath.Join(os.TempDir(), "a3")
}
