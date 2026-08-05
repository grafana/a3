package codexapp

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"sort"
	"sync"
)

// ErrMalformedSkillsList identifies a successful JSON-RPC response whose
// result does not match Codex's structured skills/list schema.
var ErrMalformedSkillsList = errors.New("malformed codex skills/list response")

// InspectedSkill is one structured Codex skills/list entry.
type InspectedSkill struct {
	Name        string
	Description string
	Location    string
	Origin      string
	Enabled     string
}

// SkillDiagnostic is one non-fatal warning reported while loading skills.
type SkillDiagnostic struct {
	Location string
	Message  string
}

// SkillInspection is the structured result of probing skills/list.
type SkillInspection struct {
	Supported   bool
	Partial     bool
	ExtraRoots  bool
	Skills      []InspectedSkill
	Diagnostics []SkillDiagnostic
}

// SkillInspectorCallbacks receive the terminal result of one inspection.
type SkillInspectorCallbacks struct {
	Complete func(SkillInspection)
	Error    func(error)
}

// SkillInspector performs the initialize and skills/list handshake without
// starting a thread or model turn.
type SkillInspector struct {
	connection *rpcConnection
	workdir    string
	callbacks  SkillInspectorCallbacks

	mu          sync.Mutex
	diagnostics []SkillDiagnostic
	extraRoots  bool
	settled     bool
}

// NewSkillInspector creates a structured inspector over app-server stdin.
func NewSkillInspector(
	stdin io.Writer,
	workdir string,
	callbacks SkillInspectorCallbacks,
) *SkillInspector {
	inspector := &SkillInspector{workdir: workdir, callbacks: callbacks}
	inspector.connection = newRPCConnection(stdin, rpcConnectionCallbacks{
		Notification: inspector.handleNotification,
		Error:        inspector.fail,
	})
	return inspector
}

// Start begins the app-server initialization handshake.
func (i *SkillInspector) Start() error {
	_, err := i.connection.request("initialize", map[string]any{
		"clientInfo": map[string]any{
			"name":    "a3",
			"title":   "a3",
			"version": clientVersion(),
		},
		"capabilities": map[string]any{"experimentalApi": true},
	}, i.handleInitializeResponse)
	return err
}

// HandleLine consumes one app-server JSONL record.
func (i *SkillInspector) HandleLine(line string) {
	i.connection.handleLine(line)
}

func (i *SkillInspector) handleInitializeResponse(response rpcResponse) error {
	if err := rpcResponseError(response); err != nil {
		return err
	}
	if err := i.connection.notify("initialized", nil); err != nil {
		return err
	}
	_, err := i.connection.request("skills/extraRoots/set", map[string]any{
		"extraRoots": []string{},
	}, i.handleExtraRootsResponse)
	return err
}

func (i *SkillInspector) handleExtraRootsResponse(response rpcResponse) error {
	if response.Error == nil {
		i.extraRoots = true
	} else if response.Error.Code != -32601 {
		return rpcResponseError(response)
	}
	params := map[string]any{"forceReload": true}
	if i.workdir != "" {
		params["cwds"] = []string{i.workdir}
	}
	_, err := i.connection.request("skills/list", params, i.handleSkillsResponse)
	return err
}

func (i *SkillInspector) handleSkillsResponse(response rpcResponse) error {
	if response.Error != nil {
		if response.Error.Code == -32601 {
			i.mu.Lock()
			diagnostics := append([]SkillDiagnostic(nil), i.diagnostics...)
			i.mu.Unlock()
			i.complete(SkillInspection{
				ExtraRoots:  i.extraRoots,
				Diagnostics: diagnostics,
			})
			return nil
		}
		return rpcResponseError(response)
	}

	var result skillsListResult
	if err := json.Unmarshal(response.Result, &result); err != nil || result.Data == nil {
		if err != nil {
			return fmt.Errorf("%w: %v", ErrMalformedSkillsList, err)
		}
		return fmt.Errorf("%w: missing data", ErrMalformedSkillsList)
	}
	if err := validateSkillsListResult(result); err != nil {
		return err
	}

	inspection := SkillInspection{Supported: true, ExtraRoots: i.extraRoots}
	for _, entry := range *result.Data {
		for _, skill := range *entry.Skills {
			enabled := "disabled"
			if *skill.Enabled {
				enabled = "enabled"
			}
			inspection.Skills = append(inspection.Skills, InspectedSkill{
				Name:        *skill.Name,
				Description: *skill.Description,
				Location:    *skill.Path,
				Origin:      codexSkillOrigin(*skill.Scope),
				Enabled:     enabled,
			})
		}
		for _, nativeErr := range *entry.Errors {
			inspection.Partial = true
			inspection.Diagnostics = append(inspection.Diagnostics, SkillDiagnostic{
				Location: *nativeErr.Path,
				Message:  *nativeErr.Message,
			})
		}
	}
	sort.SliceStable(inspection.Skills, func(left, right int) bool {
		if inspection.Skills[left].Name == inspection.Skills[right].Name {
			return inspection.Skills[left].Location < inspection.Skills[right].Location
		}
		return inspection.Skills[left].Name < inspection.Skills[right].Name
	})
	i.mu.Lock()
	diagnostics := append([]SkillDiagnostic(nil), i.diagnostics...)
	i.mu.Unlock()
	inspection.Diagnostics = append(diagnostics, inspection.Diagnostics...)
	i.complete(inspection)
	return nil
}

type skillsListResult struct {
	Data *[]skillsListEntry `json:"data"`
}

type skillsListEntry struct {
	CWD    *string            `json:"cwd"`
	Skills *[]codexSkill      `json:"skills"`
	Errors *[]codexSkillError `json:"errors"`
}

type codexSkill struct {
	Name        *string `json:"name"`
	Description *string `json:"description"`
	Path        *string `json:"path"`
	Scope       *string `json:"scope"`
	Enabled     *bool   `json:"enabled"`
}

type codexSkillError struct {
	Path    *string `json:"path"`
	Message *string `json:"message"`
}

func validateSkillsListResult(result skillsListResult) error {
	for entryIndex, entry := range *result.Data {
		if entry.CWD == nil {
			return fmt.Errorf("%w: data[%d] missing cwd", ErrMalformedSkillsList, entryIndex)
		}
		if entry.Skills == nil {
			return fmt.Errorf("%w: data[%d] missing skills", ErrMalformedSkillsList, entryIndex)
		}
		if entry.Errors == nil {
			return fmt.Errorf("%w: data[%d] missing errors", ErrMalformedSkillsList, entryIndex)
		}
		for skillIndex, skill := range *entry.Skills {
			switch {
			case skill.Name == nil || *skill.Name == "":
				return fmt.Errorf("%w: data[%d].skills[%d] missing name", ErrMalformedSkillsList, entryIndex, skillIndex)
			case skill.Description == nil:
				return fmt.Errorf("%w: data[%d].skills[%d] missing description", ErrMalformedSkillsList, entryIndex, skillIndex)
			case skill.Path == nil || *skill.Path == "":
				return fmt.Errorf("%w: data[%d].skills[%d] missing path", ErrMalformedSkillsList, entryIndex, skillIndex)
			case skill.Scope == nil:
				return fmt.Errorf("%w: data[%d].skills[%d] missing scope", ErrMalformedSkillsList, entryIndex, skillIndex)
			case skill.Enabled == nil:
				return fmt.Errorf("%w: data[%d].skills[%d] missing enabled", ErrMalformedSkillsList, entryIndex, skillIndex)
			}
		}
		for errorIndex, nativeErr := range *entry.Errors {
			if nativeErr.Path == nil || nativeErr.Message == nil {
				return fmt.Errorf("%w: data[%d].errors[%d] missing path or message", ErrMalformedSkillsList, entryIndex, errorIndex)
			}
		}
	}
	return nil
}

func codexSkillOrigin(scope string) string {
	switch scope {
	case "system":
		return "builtin"
	case "user":
		return "user"
	case "repo":
		return "project"
	default:
		return ""
	}
}

func (i *SkillInspector) handleNotification(method string, params json.RawMessage) {
	var diagnostic SkillDiagnostic
	switch method {
	case "configWarning":
		var warning struct {
			Summary string `json:"summary"`
			Details string `json:"details"`
			Path    string `json:"path"`
		}
		if json.Unmarshal(params, &warning) != nil || warning.Summary == "" {
			return
		}
		diagnostic.Location = warning.Path
		diagnostic.Message = warning.Summary
		if warning.Details != "" {
			diagnostic.Message += ": " + warning.Details
		}
	case "warning":
		var warning struct {
			Message string `json:"message"`
		}
		if json.Unmarshal(params, &warning) != nil || warning.Message == "" {
			return
		}
		diagnostic.Message = warning.Message
	default:
		return
	}
	i.mu.Lock()
	if !i.settled {
		i.diagnostics = append(i.diagnostics, diagnostic)
	}
	i.mu.Unlock()
}

func (i *SkillInspector) complete(inspection SkillInspection) {
	i.mu.Lock()
	if i.settled {
		i.mu.Unlock()
		return
	}
	i.settled = true
	callback := i.callbacks.Complete
	i.mu.Unlock()
	if callback != nil {
		callback(inspection)
	}
}

func (i *SkillInspector) fail(err error) {
	if err == nil {
		return
	}
	i.mu.Lock()
	if i.settled {
		i.mu.Unlock()
		return
	}
	i.settled = true
	callback := i.callbacks.Error
	i.mu.Unlock()
	if callback != nil {
		callback(err)
	}
}
