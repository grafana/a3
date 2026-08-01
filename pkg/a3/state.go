package a3

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// RunInfo is the durable state snapshot a3 writes for a running or completed
// process.
//
// The CLI reads these records for `a3 ps` and `a3 kill`. Prompt and
// OutputLogDir are intentionally omitted from JSON so state files do not store
// prompt content or local logging policy.
type RunInfo struct {
	ID              string         `json:"id"`
	Name            string         `json:"name,omitempty"`
	Provider        Provider       `json:"provider"`
	ModelName       string         `json:"model_name,omitempty"`
	Prompt          string         `json:"-"`
	Workdir         string         `json:"workdir"`
	OutputLogDir    string         `json:"-"`
	CommandPath     string         `json:"command_path,omitempty"`
	CommandArgCount int            `json:"command_arg_count,omitempty"`
	StartedAt       time.Time      `json:"started_at"`
	UpdatedAt       time.Time      `json:"updated_at"`
	PID             int            `json:"pid"`
	PGID            int            `json:"pgid"`
	Status          string         `json:"status"`
	Conversation    ConversationID `json:"conversation"`
}

func ListRuns(stateDir string) ([]RunInfo, error) {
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
	out := make([]RunInfo, 0, len(entries))
	for _, entry := range entries {
		if entry.IsDir() || filepath.Ext(entry.Name()) != ".json" {
			continue
		}
		b, err := os.ReadFile(filepath.Join(stateDir, entry.Name()))
		if err != nil {
			return nil, err
		}
		var info RunInfo
		if err := json.Unmarshal(b, &info); err != nil {
			return nil, err
		}
		out = append(out, info)
	}
	return out, nil
}

func SignalRun(stateDir, id string, hard bool) error {
	runs, err := ListRuns(stateDir)
	if err != nil {
		return err
	}
	for _, run := range runs {
		if run.ID != id {
			continue
		}
		if run.PGID <= 0 {
			return errors.New("run has no process group")
		}
		if hard {
			return killProcessGroup(run.PGID)
		}
		return signalProcessGroup(run.PGID)
	}
	return os.ErrNotExist
}

func writeRunState(stateDir string, r *Run, status string) error {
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
		var existing RunInfo
		if json.Unmarshal(b, &existing) == nil && !existing.StartedAt.IsZero() {
			started = existing.StartedAt
		}
	}
	info := RunInfo{
		ID:              r.id,
		Name:            r.taskName,
		Provider:        r.req.Provider,
		ModelName:       r.modelName(),
		Workdir:         r.spec.Workdir,
		CommandPath:     r.spec.Path,
		CommandArgCount: len(r.spec.Args),
		StartedAt:       started,
		UpdatedAt:       now,
		PID:             r.PID(),
		PGID:            r.PGID(),
		Status:          status,
		Conversation:    r.req.Conversation,
	}
	b, err := json.MarshalIndent(info, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, b, 0o644)
}

func (r *Run) modelName() string {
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
