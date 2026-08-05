package a3

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// ConversationInfo is the durable state snapshot a3 writes for a running or
// completed conversation.
//
// The CLI reads these records for `a3 conversations` and `a3 stop`. Prompt and
// OutputLogDir are intentionally omitted from JSON so state files do not store
// prompt content or local logging policy.
type ConversationInfo struct {
	// ID is the durable conversation identifier.
	//
	// Conversation IDs look like a3-conversation-YYYYMMDDTHHMMSS-xxxxxxxxxxxx, where the
	// timestamp is UTC and the suffix is 12 lowercase hex characters.
	ID string `json:"id"`
	// Name is the optional task name supplied in Request.
	Name string `json:"name,omitempty"`
	// Provider is the provider used by the conversation.
	Provider Provider `json:"provider"`
	// ModelName is the explicitly selected provider model when known.
	ModelName string `json:"model_name,omitempty"`
	// Prompt is available to in-process lifecycle callbacks but is never persisted.
	Prompt string `json:"-"`
	// Workdir is the provider process working directory.
	Workdir string `json:"workdir"`
	// OutputLogDir is available to lifecycle callbacks but is never persisted.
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
	// PGID is the provider process group ID used by StopConversation.
	PGID int `json:"pgid"`
	// Status is the persisted lifecycle status, such as running or exited.
	Status string `json:"status"`
	// ConversationRefs is the provider continuation state recorded for the conversation.
	ConversationRefs ConversationRefs `json:"conversation_refs"`
}

// ListConversations reads persisted conversation state from stateDir.
//
// Empty stateDir uses the default user state directory. Missing state
// directories are treated as an empty conversation list.
func ListConversations(stateDir string) ([]ConversationInfo, error) {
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
	out := make([]ConversationInfo, 0, len(entries))
	for _, entry := range entries {
		if entry.IsDir() || filepath.Ext(entry.Name()) != ".json" {
			continue
		}
		b, err := os.ReadFile(filepath.Join(stateDir, entry.Name()))
		if err != nil {
			return nil, err
		}
		var info ConversationInfo
		if err := json.Unmarshal(b, &info); err != nil {
			return nil, err
		}
		out = append(out, info)
	}
	return out, nil
}

// StopConversation stops a persisted conversation by ID.
//
// When force is false it signals the provider process group gracefully. When force is true
// it kills the process group. os.ErrNotExist is returned when id is unknown.
func StopConversation(stateDir, id string, force bool) error {
	conversations, err := ListConversations(stateDir)
	if err != nil {
		return err
	}
	for _, conversation := range conversations {
		if conversation.ID != id {
			continue
		}
		if conversation.PGID <= 0 {
			return errors.New("process has no process group")
		}
		if force {
			return killProcessGroup(conversation.PGID)
		}
		return signalProcessGroup(conversation.PGID)
	}
	return os.ErrNotExist
}

func writeConversationState(stateDir string, r *Conversation, status string) error {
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
		var existing ConversationInfo
		if json.Unmarshal(b, &existing) == nil && !existing.StartedAt.IsZero() {
			started = existing.StartedAt
		}
	}
	info := ConversationInfo{
		ID:               r.id,
		Name:             r.req.Name,
		Provider:         r.req.Provider,
		ModelName:        r.modelName(),
		Workdir:          r.spec.Workdir,
		CommandPath:      r.spec.Path,
		CommandArgCount:  len(r.spec.Args),
		StartedAt:        started,
		UpdatedAt:        now,
		PID:              r.pid(),
		PGID:             r.pgid(),
		Status:           status,
		ConversationRefs: r.stateConversationRefs(),
	}
	b, err := json.MarshalIndent(info, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, b, 0o644)
}

func (r *Conversation) stateConversationRefs() ConversationRefs {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.result.ConversationRefs
}

func (r *Conversation) modelName() string {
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
