package pi

// A turn can fork the session before its prompt, and read the session's entries around
// its prompt, so a caller can rewind the session to before the turn later. Pi runs RPC
// commands concurrently, so each step waits for Pi's answer to the step before it.

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/grafana/a3/internal/providers"
)

const piTreeResultStatusKey = "__grafana_tree_result"

type piTreeCommandResult struct {
	OK          bool   `json:"ok"`
	Op          string `json:"op"`
	LeafID      string `json:"leafId"`
	SummaryID   string `json:"summaryId"`
	SummaryText string `json:"summaryText"`
	Error       string `json:"error"`
}

func (p *Runtime) recordTreeCommandResult(statusText *string) {
	if statusText == nil {
		return
	}
	var res piTreeCommandResult
	if json.Unmarshal([]byte(*statusText), &res) != nil {
		return
	}
	p.mu.Lock()
	p.navigateResult = &res
	p.mu.Unlock()
}

// ErrTurnStarting reports a steer while a3 still prepares the turn's first
// command.
var ErrTurnStarting = errors.New("pi has not started the turn yet")

// TurnStart is the first command of a turn.
type TurnStart struct {
	// Prompt and Images are the user message.
	Prompt string
	Images []providers.Image
	// Compact runs Pi's compact command instead of the prompt.
	Compact             bool
	CompactInstructions string
	// ForkBefore is a user message entry of the session. Pi forks the
	// session before it, and the turn runs in the fork.
	ForkBefore string
	// NavigateTo moves Pi's session tree leaf via NavigateCommand before the
	// turn's prompt, staying in the same session file.
	NavigateTo      string
	NavigateCommand string
	// SetModel applies provider/modelId via RPC set_model before the prompt.
	SetModel string
	// ThinkingLevel applies Pi's RPC set_thinking_level after SetModel.
	ThinkingLevel string
	// ReadEntries reads the session's entries before the first command and
	// again when the turn settles, before the session state.
	ReadEntries bool
}

type piModelRef struct {
	Provider string `json:"provider"`
	ID       string `json:"id"`
}

type piImage struct {
	Type     string `json:"type"`
	Data     string `json:"data"`
	MimeType string `json:"mimeType"`
}

// Start sends the turn's first command, after any fork, tree navigation, model
// or thinking setup, and initial entry read that turn asks for.
func (p *Runtime) Start(turn TurnStart) error {
	p.mu.Lock()
	if p.failed != nil {
		err := p.failed
		p.mu.Unlock()
		return err
	}
	if p.closing || p.stdinClosed {
		p.mu.Unlock()
		return ErrInputClosed
	}
	// The first command's answer is due from now, so closed input does not
	// end the turn while a3 prepares start steps.
	p.active = true
	p.pendingPromptResponses++
	p.start = &turn
	p.mu.Unlock()
	return p.nextStartStep()
}

// nextStartStep writes the turn's next start command. Each one clears its
// field of p.start; the first command clears p.start.
func (p *Runtime) nextStartStep() error {
	p.mu.Lock()
	turn := p.start
	if turn == nil {
		p.mu.Unlock()
		return nil
	}
	id := p.nextRequestIDLocked()
	var command any
	var name string
	clearStart := false
	switch {
	case turn.ForkBefore != "":
		command = struct {
			ID      string `json:"id"`
			Type    string `json:"type"`
			EntryID string `json:"entryId"`
		}{ID: id, Type: "fork", EntryID: turn.ForkBefore}
		name = "fork"
		turn.ForkBefore = ""
		p.startRequestID, p.startCommand = id, name
	case turn.NavigateTo != "" && turn.NavigateCommand != "":
		payload, err := json.Marshal(struct {
			Op       string `json:"op"`
			TargetID string `json:"targetId"`
		}{Op: "navigate", TargetID: turn.NavigateTo})
		if err != nil {
			p.mu.Unlock()
			p.fail(fmt.Errorf("encode pi navigate command: %w", err))
			return err
		}
		command = struct {
			ID      string `json:"id"`
			Type    string `json:"type"`
			Message string `json:"message"`
		}{ID: id, Type: "prompt", Message: "/" + turn.NavigateCommand + " " + string(payload)}
		name = "navigate"
		turn.NavigateTo = ""
		p.navigateResult = nil
		p.navigateErr = nil
		p.verifyNavLeaf = false
		p.expectedStartLeaf = ""
		p.startRequestID, p.startCommand = id, name
	case turn.SetModel != "" && strings.Count(turn.SetModel, "/") > 1 && !p.modelsQueried:
		command = struct {
			ID   string `json:"id"`
			Type string `json:"type"`
		}{ID: id, Type: "get_available_models"}
		name = "get_available_models"
		p.modelsQueried = true
		p.startRequestID, p.startCommand = id, name
	case turn.SetModel != "":
		provider, modelID, ok := resolvePiModelSlug(turn.SetModel, p.reportedModels)
		turn.SetModel = ""
		if !ok {
			p.mu.Unlock()
			return p.nextStartStep()
		}
		command = struct {
			ID       string `json:"id"`
			Type     string `json:"type"`
			Provider string `json:"provider"`
			ModelID  string `json:"modelId"`
		}{ID: id, Type: "set_model", Provider: provider, ModelID: modelID}
		name = "set_model"
		p.startRequestID, p.startCommand = id, name
	case turn.ThinkingLevel != "":
		command = struct {
			ID    string `json:"id"`
			Type  string `json:"type"`
			Level string `json:"level"`
		}{ID: id, Type: "set_thinking_level", Level: turn.ThinkingLevel}
		name = "set_thinking_level"
		turn.ThinkingLevel = ""
		p.startRequestID, p.startCommand = id, name
	case turn.ReadEntries:
		command = struct {
			ID   string `json:"id"`
			Type string `json:"type"`
		}{ID: id, Type: "get_entries"}
		name = "get_entries"
		turn.ReadEntries = false
		p.startRequestID, p.startCommand = id, name
	case turn.Compact:
		command = struct {
			ID                 string `json:"id"`
			Type               string `json:"type"`
			CustomInstructions string `json:"customInstructions,omitempty"`
		}{ID: id, Type: "compact", CustomInstructions: turn.CompactInstructions}
		name = "compact"
		clearStart = true
	default:
		command = promptCommand(id, turn.Prompt, turn.Images)
		name = "prompt"
		clearStart = true
	}
	p.mu.Unlock()
	if err := p.writeJSON(command); err != nil {
		err = fmt.Errorf("write pi rpc %s: %w", name, err)
		p.fail(err)
		return err
	}
	if clearStart {
		p.mu.Lock()
		p.start = nil
		p.wakeStartWaitersLocked()
		p.mu.Unlock()
	}
	return nil
}

func resolvePiModelSlug(slug string, reported []piModelRef) (string, string, bool) {
	for _, model := range reported {
		if model.Provider != "" && model.ID != "" && model.Provider+"/"+model.ID == slug {
			return model.Provider, model.ID, true
		}
	}
	provider, modelID, ok := strings.Cut(slug, "/")
	if !ok || provider == "" || modelID == "" {
		return "", "", false
	}
	return provider, modelID, true
}

type promptRequest struct {
	ID                string    `json:"id"`
	Type              string    `json:"type"`
	Message           string    `json:"message"`
	Images            []piImage `json:"images,omitempty"`
	StreamingBehavior string    `json:"streamingBehavior"`
}

func promptCommand(id, text string, images []providers.Image) promptRequest {
	command := promptRequest{ID: id, Type: "prompt", Message: text, StreamingBehavior: "steer"}
	for _, image := range images {
		command.Images = append(command.Images, piImage{Type: "image", Data: image.Data, MimeType: image.MediaType})
	}
	return command
}

// answerStartStep handles Pi's answer to a start step, then sends the next
// start command. It reports false for any other response.
func (p *Runtime) answerStartStep(id string, success bool, errorMessage string, data json.RawMessage) bool {
	p.mu.Lock()
	if id == "" || id != p.startRequestID {
		p.mu.Unlock()
		return false
	}
	command := p.startCommand
	p.startRequestID, p.startCommand = "", ""
	p.mu.Unlock()
	switch command {
	case "fork":
		var result struct {
			Cancelled bool `json:"cancelled"`
		}
		if !success {
			if errorMessage == "" {
				errorMessage = "command failed"
			}
			p.fail(fmt.Errorf("pi rpc fork: %s", errorMessage))
			return true
		}
		if err := json.Unmarshal(data, &result); err != nil {
			p.fail(fmt.Errorf("decode pi rpc fork: %w", err))
			return true
		}
		if result.Cancelled {
			p.fail(errors.New("pi rpc fork: an extension canceled the fork"))
			return true
		}
	case "navigate":
		if !success {
			if errorMessage == "" {
				errorMessage = "command failed"
			}
			p.fail(fmt.Errorf("pi rpc navigate: %s", errorMessage))
			return true
		}
		var result struct {
			Disposition string `json:"disposition"`
		}
		if len(data) > 0 && json.Unmarshal(data, &result) == nil && result.Disposition != "" && result.Disposition != "handled" {
			p.fail(errors.New("pi rpc navigate: navigation command was not handled"))
			return true
		}
		p.mu.Lock()
		navErr := p.navigateErr
		navRes := p.navigateResult
		p.navigateErr = nil
		p.navigateResult = nil
		p.mu.Unlock()
		if navErr != nil {
			p.fail(navErr)
			return true
		}
		if navRes == nil {
			p.fail(errors.New("pi rpc navigate: navigation command did not report a result"))
			return true
		}
		if !navRes.OK {
			msg := strings.TrimSpace(navRes.Error)
			if msg == "" {
				msg = "session tree navigation failed"
			}
			p.fail(fmt.Errorf("pi rpc navigate: %s", msg))
			return true
		}
		p.mu.Lock()
		p.verifyNavLeaf = true
		p.expectedStartLeaf = navRes.LeafID
		p.mu.Unlock()
	case "get_available_models":
		if success {
			var list struct {
				Models []piModelRef `json:"models"`
			}
			if json.Unmarshal(data, &list) == nil {
				p.mu.Lock()
				p.reportedModels = list.Models
				p.mu.Unlock()
			}
		}
	case "set_model":
		if !success && errorMessage != "" {
			p.fail(fmt.Errorf("pi rpc set_model: %s", errorMessage))
			return true
		}
	case "set_thinking_level":
		// Older models or Pi versions may not support a requested thinking level;
		// continue with Pi's fallback level rather than aborting the turn.
	case "get_entries":
		var listing struct {
			LeafID  *string `json:"leafId"`
			Entries []struct {
				ID       string `json:"id"`
				ParentID string `json:"parentId"`
				Type     string `json:"type"`
			} `json:"entries"`
		}
		if success && json.Unmarshal(data, &listing) == nil {
			gotLeaf := ""
			if listing.LeafID != nil {
				gotLeaf = *listing.LeafID
			}
			p.mu.Lock()
			verify := p.verifyNavLeaf
			expected := p.expectedStartLeaf
			p.verifyNavLeaf = false
			p.expectedStartLeaf = ""
			if verify && !piLeafMatchesExpected(gotLeaf, expected, listing.Entries) {
				p.mu.Unlock()
				p.fail(fmt.Errorf("pi rpc navigate: expected session leaf %q, got %q", expected, gotLeaf))
				return true
			}
			p.wantEndEntries = true
			p.readEntriesAtEnd = true
			p.startLeaf = gotLeaf
			p.mu.Unlock()
		} else {
			p.mu.Lock()
			verify := p.verifyNavLeaf
			p.verifyNavLeaf = false
			p.expectedStartLeaf = ""
			p.mu.Unlock()
			if verify {
				p.fail(errors.New("pi rpc navigate: could not verify session leaf"))
				return true
			}
		}
	}
	// nextStartStep fails the turn itself when it cannot write.
	_ = p.nextStartStep()
	return true
}

// piLeafMatchesExpected checks that gotLeaf equals expected, allowing
// set_model / set_thinking_level metadata entries appended immediately after
// navigateTree on that same branch.
func piLeafMatchesExpected(gotLeaf, expected string, entries []struct {
	ID       string `json:"id"`
	ParentID string `json:"parentId"`
	Type     string `json:"type"`
}) bool {
	if gotLeaf == expected {
		return true
	}
	if len(entries) == 0 {
		return false
	}
	byID := make(map[string]struct {
		parentID string
		kind     string
	}, len(entries))
	for _, entry := range entries {
		byID[entry.ID] = struct {
			parentID string
			kind     string
		}{parentID: entry.ParentID, kind: entry.Type}
	}
	for id, steps := gotLeaf, 0; steps <= len(entries); steps++ {
		if id == expected {
			return true
		}
		meta, ok := byID[id]
		if !ok {
			return false
		}
		if meta.kind != "model_change" && meta.kind != "thinking_level_change" {
			return false
		}
		id = meta.parentID
	}
	return false
}

// answerEndEntries handles Pi's answer to the read of the entries when the
// turn settled, and reports false for any other response. The session state
// follows either way.
func (p *Runtime) answerEndEntries(id string) bool {
	p.mu.Lock()
	if id == "" || id != p.endEntriesRequestID {
		p.mu.Unlock()
		return false
	}
	p.endEntriesRequestID = ""
	p.mu.Unlock()
	if err := p.requestState(); err != nil {
		p.fail(fmt.Errorf("request pi rpc state: %w", err))
	}
	return true
}

// requestEndEntriesLocked writes the read of the entries that comes before the
// session state, once. It reports whether the state waits for it. The caller
// holds p.mu; requestEndEntriesLocked releases it when it reports true.
func (p *Runtime) requestEndEntriesLocked() (bool, error) {
	if p.endEntriesRequestID != "" {
		p.mu.Unlock()
		return true, nil
	}
	if !p.readEntriesAtEnd {
		return false, nil
	}
	p.readEntriesAtEnd = false
	id := p.nextRequestIDLocked()
	p.endEntriesRequestID = id
	since := p.startLeaf
	p.mu.Unlock()
	command := struct {
		ID    string `json:"id"`
		Type  string `json:"type"`
		Since string `json:"since,omitempty"`
	}{ID: id, Type: "get_entries", Since: since}
	return true, p.writeJSON(command)
}
