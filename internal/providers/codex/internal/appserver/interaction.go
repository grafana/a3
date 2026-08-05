package codexapp

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/mail"
	"net/url"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/grafana/a3/internal/providers"
)

const (
	rpcMethodNotFound      = -32601
	rpcInvalidParams       = -32602
	commandApprovalRPC     = "item/commandExecution/requestApproval"
	fileChangeApprovalRPC  = "item/fileChange/requestApproval"
	permissionsApprovalRPC = "item/permissions/requestApproval"
	toolUserInputRPC       = "item/tool/requestUserInput"
	mcpElicitationRPC      = "mcpServer/elicitation/request"
)

func (r *Runtime) handleServerRequest(id json.RawMessage, method string, params json.RawMessage) {
	if !validServerRequestID(id) {
		r.fail(errors.New("decode codex app-server request: invalid id"))
		return
	}
	var err error
	switch method {
	case commandApprovalRPC:
		err = r.handleCommandApproval(id, params)
	case fileChangeApprovalRPC:
		err = r.handleFileChangeApproval(id, params)
	case permissionsApprovalRPC:
		err = r.handlePermissionsApproval(id, params)
	case toolUserInputRPC:
		err = r.handleToolUserInput(id, params)
	case mcpElicitationRPC:
		err = r.handleMCPElicitation(id, params)
	default:
		err = r.writeRPCError(id, rpcMethodNotFound, "Method not found")
	}
	if err != nil {
		r.fail(fmt.Errorf("handle codex app-server request %q: %w", method, err))
	}
}

func validServerRequestID(id json.RawMessage) bool {
	id = bytes.TrimSpace(id)
	if len(id) == 0 || bytes.Equal(id, []byte("null")) || !json.Valid(id) {
		return false
	}
	if id[0] == '"' {
		var value string
		return json.Unmarshal(id, &value) == nil
	}
	var value int64
	return json.Unmarshal(id, &value) == nil
}

type commandApprovalParams struct {
	ThreadID              string                   `json:"threadId"`
	TurnID                string                   `json:"turnId"`
	ItemID                string                   `json:"itemId"`
	StartedAtMS           *int64                   `json:"startedAtMs"`
	Command               *string                  `json:"command"`
	Cwd                   *string                  `json:"cwd"`
	Reason                *string                  `json:"reason"`
	AvailableDecisions    []json.RawMessage        `json:"availableDecisions"`
	AdditionalPermissions json.RawMessage          `json:"additionalPermissions"`
	NetworkContext        *networkApprovalContext  `json:"networkApprovalContext"`
	CommandActions        json.RawMessage          `json:"commandActions"`
	ProposedExecpolicy    []string                 `json:"proposedExecpolicyAmendment"`
	ProposedNetwork       []networkPolicyAmendment `json:"proposedNetworkPolicyAmendments"`
}

type networkApprovalContext struct {
	Host     string `json:"host"`
	Protocol string `json:"protocol"`
}

type networkPolicyAmendment struct {
	Host   string `json:"host"`
	Action string `json:"action"`
}

func (r *Runtime) handleCommandApproval(id, raw json.RawMessage) error {
	var params commandApprovalParams
	if err := json.Unmarshal(raw, &params); err != nil || params.ThreadID == "" || params.TurnID == "" || params.ItemID == "" || params.StartedAtMS == nil {
		return r.writeRPCError(id, rpcInvalidParams, "Invalid params")
	}
	if !validCommandApprovalContext(params) {
		return r.writeRPCError(id, rpcInvalidParams, "Invalid params")
	}
	decline := json.RawMessage(`"decline"`)
	if len(params.AvailableDecisions) == 0 {
		return r.writeRPCResult(id, map[string]any{"decision": decline})
	}
	decisions, native, err := commandApprovalDecisions(params.AvailableDecisions)
	if err != nil {
		return r.writeRPCError(id, rpcInvalidParams, "Invalid params")
	}
	if !r.config.Interactions || r.callbacks.Interaction == nil {
		return r.writeRPCResult(id, map[string]any{"decision": decline})
	}
	command := stringValue(params.Command)
	workdir := stringValue(params.Cwd)
	reason := stringValue(params.Reason)
	request := providers.Interaction{
		Kind:      providers.InteractionKindPermission,
		Title:     "Approve command?",
		Message:   firstNonEmpty(reason, command),
		Decisions: decisions,
		Context: providers.InteractionContext{
			Tool: "command", Command: command, Workdir: workdir, Reason: reason,
			Detail: commandApprovalSummary(params),
		},
		Respond: func(ctx context.Context, response providers.InteractionResponse) error {
			if err := ctx.Err(); err != nil {
				return err
			}
			decision := decline
			if !response.Cancel {
				if response.Decision < 0 || response.Decision >= len(native) {
					return errors.New("invalid normalized Codex command approval response")
				}
				decision = native[response.Decision]
			}
			return r.writeInteractionResult(id, map[string]any{"decision": decision})
		},
	}
	r.relayServerRequest(id, request)
	return nil
}

func commandApprovalDecisions(offered []json.RawMessage) ([]providers.InteractionDecision, []json.RawMessage, error) {
	display := make([]providers.InteractionDecision, 0, len(offered))
	native := make([]json.RawMessage, 0, len(offered))
	for _, raw := range offered {
		decision, err := describeCommandDecision(raw)
		if err != nil {
			return nil, nil, err
		}
		display = append(display, decision)
		native = append(native, append(json.RawMessage(nil), raw...))
	}
	return display, native, nil
}

func validCommandApprovalContext(params commandApprovalParams) bool {
	if len(bytes.TrimSpace(params.AdditionalPermissions)) > 0 && !isJSONNull(params.AdditionalPermissions) && !validPermissionProfile(params.AdditionalPermissions) {
		return false
	}
	if params.NetworkContext != nil {
		if params.NetworkContext.Host == "" {
			return false
		}
		switch params.NetworkContext.Protocol {
		case "http", "https", "socks5Tcp", "socks5Udp":
		default:
			return false
		}
	}
	for _, amendment := range params.ProposedNetwork {
		if amendment.Host == "" || (amendment.Action != "allow" && amendment.Action != "deny") {
			return false
		}
	}
	if len(bytes.TrimSpace(params.CommandActions)) > 0 && !isJSONNull(params.CommandActions) {
		_, ok := commandActionSummary(params.CommandActions)
		if !ok {
			return false
		}
	}
	return true
}

func commandApprovalSummary(params commandApprovalParams) string {
	parts := make([]string, 0, 5)
	if actionSummary, ok := commandActionSummary(params.CommandActions); ok && actionSummary != "" {
		parts = append(parts, actionSummary)
	}
	if len(bytes.TrimSpace(params.AdditionalPermissions)) > 0 && !isJSONNull(params.AdditionalPermissions) {
		parts = append(parts, permissionSummary(params.AdditionalPermissions))
	}
	if params.NetworkContext != nil {
		parts = append(parts, fmt.Sprintf("%s access to %s", params.NetworkContext.Protocol, params.NetworkContext.Host))
	}
	if len(params.ProposedExecpolicy) > 0 {
		parts = append(parts, "persistent command policy available")
	}
	if len(params.ProposedNetwork) > 0 {
		parts = append(parts, "persistent network policy available")
	}
	return boundedDisplay(strings.Join(parts, "; "))
}

func commandActionSummary(raw json.RawMessage) (string, bool) {
	if len(bytes.TrimSpace(raw)) == 0 || isJSONNull(raw) {
		return "", true
	}
	var actions []json.RawMessage
	if json.Unmarshal(raw, &actions) != nil {
		return "", false
	}
	types := make([]string, 0, len(actions))
	seen := make(map[string]struct{}, len(actions))
	for _, rawAction := range actions {
		var discriminator struct {
			Type string `json:"type"`
		}
		if json.Unmarshal(rawAction, &discriminator) != nil || !validCommandAction(rawAction, discriminator.Type) {
			return "", false
		}
		if _, exists := seen[discriminator.Type]; !exists {
			seen[discriminator.Type] = struct{}{}
			types = append(types, discriminator.Type)
		}
	}
	if len(types) == 0 {
		return "", true
	}
	return "command actions: " + strings.Join(types, ", "), true
}

func validCommandAction(raw json.RawMessage, actionType string) bool {
	switch actionType {
	case "read":
		var action struct {
			Type    string  `json:"type"`
			Command *string `json:"command"`
			Name    *string `json:"name"`
			Path    *string `json:"path"`
		}
		return decodeStrict(raw, &action) == nil && action.Command != nil && action.Name != nil && action.Path != nil && filepath.IsAbs(*action.Path)
	case "listFiles":
		var action struct {
			Type    string  `json:"type"`
			Command *string `json:"command"`
			Path    *string `json:"path"`
		}
		return decodeStrict(raw, &action) == nil && action.Command != nil
	case "search":
		var action struct {
			Type    string  `json:"type"`
			Command *string `json:"command"`
			Path    *string `json:"path"`
			Query   *string `json:"query"`
		}
		return decodeStrict(raw, &action) == nil && action.Command != nil
	case "unknown":
		var action struct {
			Type    string  `json:"type"`
			Command *string `json:"command"`
		}
		return decodeStrict(raw, &action) == nil && action.Command != nil
	default:
		return false
	}
}

func describeCommandDecision(raw json.RawMessage) (providers.InteractionDecision, error) {
	var value string
	if json.Unmarshal(raw, &value) == nil {
		switch value {
		case "accept":
			return allowDecision("Allow once", providers.InteractionScopeOnce), nil
		case "acceptForSession":
			return allowDecision("Allow for conversation", providers.InteractionScopeConversation), nil
		case "decline":
			return denyDecision("Deny", providers.InteractionScopeOnce), nil
		case "cancel":
			return denyDecision("Cancel turn", providers.InteractionScopeOnce), nil
		default:
			return providers.InteractionDecision{}, errors.New("unknown command approval decision")
		}
	}
	var valueObject map[string]json.RawMessage
	if json.Unmarshal(raw, &valueObject) != nil || len(valueObject) != 1 {
		return providers.InteractionDecision{}, errors.New("malformed command approval decision")
	}
	if _, ok := valueObject["acceptWithExecpolicyAmendment"]; ok {
		var value struct {
			ExecpolicyAmendment *[]string `json:"execpolicy_amendment"`
		}
		if json.Unmarshal(valueObject["acceptWithExecpolicyAmendment"], &value) != nil || value.ExecpolicyAmendment == nil {
			return providers.InteractionDecision{}, errors.New("malformed execpolicy amendment")
		}
		return allowDecision("Allow and remember command", providers.InteractionScopePersistent), nil
	}
	if amendment, ok := valueObject["applyNetworkPolicyAmendment"]; ok {
		var value struct {
			NetworkPolicyAmendment struct {
				Host   string `json:"host"`
				Action string `json:"action"`
			} `json:"network_policy_amendment"`
		}
		if json.Unmarshal(amendment, &value) != nil || value.NetworkPolicyAmendment.Host == "" || (value.NetworkPolicyAmendment.Action != "allow" && value.NetworkPolicyAmendment.Action != "deny") {
			return providers.InteractionDecision{}, errors.New("malformed network policy amendment")
		}
		label := strings.ToUpper(value.NetworkPolicyAmendment.Action[:1]) + value.NetworkPolicyAmendment.Action[1:] + " " + value.NetworkPolicyAmendment.Host
		if value.NetworkPolicyAmendment.Action == "deny" {
			return denyDecision(label, providers.InteractionScopePersistent), nil
		}
		return allowDecision(label, providers.InteractionScopePersistent), nil
	}
	return providers.InteractionDecision{}, errors.New("unknown structured command approval decision")
}

func allowDecision(label string, scope providers.InteractionDecisionScope) providers.InteractionDecision {
	return providers.InteractionDecision{Label: label, Effect: providers.InteractionDecisionAllow, Scope: scope}
}

func denyDecision(label string, scope providers.InteractionDecisionScope) providers.InteractionDecision {
	return providers.InteractionDecision{Label: label, Effect: providers.InteractionDecisionDeny, Scope: scope}
}

func stringValue(value *string) string {
	if value == nil {
		return ""
	}
	return *value
}

func firstNonEmpty(values ...string) string {
	for _, value := range values {
		if value != "" {
			return value
		}
	}
	return ""
}

type fileChangeApprovalParams struct {
	ThreadID    string  `json:"threadId"`
	TurnID      string  `json:"turnId"`
	ItemID      string  `json:"itemId"`
	StartedAtMS *int64  `json:"startedAtMs"`
	Reason      *string `json:"reason"`
	GrantRoot   *string `json:"grantRoot"`
}

func (r *Runtime) handleFileChangeApproval(id, raw json.RawMessage) error {
	var params fileChangeApprovalParams
	if json.Unmarshal(raw, &params) != nil || params.ThreadID == "" || params.TurnID == "" || params.ItemID == "" || params.StartedAtMS == nil {
		return r.writeRPCError(id, rpcInvalidParams, "Invalid params")
	}
	if !r.config.Interactions || r.callbacks.Interaction == nil {
		return r.writeRPCResult(id, map[string]any{"decision": "decline"})
	}
	native := []json.RawMessage{json.RawMessage(`"accept"`), json.RawMessage(`"acceptForSession"`), json.RawMessage(`"decline"`)}
	request := providers.Interaction{
		Kind:    providers.InteractionKindPermission,
		Title:   "Approve file changes?",
		Message: stringValue(params.Reason),
		Decisions: []providers.InteractionDecision{
			allowDecision("Allow once", providers.InteractionScopeOnce),
			allowDecision("Allow for conversation", providers.InteractionScopeConversation),
			denyDecision("Deny", providers.InteractionScopeOnce),
		},
		Context: providers.InteractionContext{
			Tool: "file-change", Reason: stringValue(params.Reason), Detail: stringValue(params.GrantRoot),
		},
		Respond: decisionResponder(r, id, native, json.RawMessage(`"decline"`)),
	}
	r.relayServerRequest(id, request)
	return nil
}

func decisionResponder(r *Runtime, id json.RawMessage, native []json.RawMessage, denied json.RawMessage) func(context.Context, providers.InteractionResponse) error {
	return func(ctx context.Context, response providers.InteractionResponse) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		decision := denied
		if !response.Cancel {
			if response.Decision < 0 || response.Decision >= len(native) {
				return errors.New("invalid normalized Codex approval response")
			}
			decision = native[response.Decision]
		}
		return r.writeInteractionResult(id, map[string]any{"decision": decision})
	}
}

type permissionsApprovalParams struct {
	ThreadID    string          `json:"threadId"`
	TurnID      string          `json:"turnId"`
	ItemID      string          `json:"itemId"`
	StartedAtMS *int64          `json:"startedAtMs"`
	Cwd         string          `json:"cwd"`
	Reason      *string         `json:"reason"`
	Permissions json.RawMessage `json:"permissions"`
}

func (r *Runtime) handlePermissionsApproval(id, raw json.RawMessage) error {
	var params permissionsApprovalParams
	if json.Unmarshal(raw, &params) != nil || params.ThreadID == "" || params.TurnID == "" || params.ItemID == "" || params.StartedAtMS == nil || params.Cwd == "" || !validPermissionProfile(params.Permissions) {
		return r.writeRPCError(id, rpcInvalidParams, "Invalid params")
	}
	denyResult := map[string]any{"permissions": map[string]any{}, "scope": "turn"}
	if !r.config.Interactions || r.callbacks.Interaction == nil {
		return r.writeRPCResult(id, denyResult)
	}
	request := providers.Interaction{
		Kind:    providers.InteractionKindPermission,
		Title:   "Grant additional permissions?",
		Message: stringValue(params.Reason),
		Decisions: []providers.InteractionDecision{
			allowDecision("Allow for this turn", providers.InteractionScopeOnce),
			allowDecision("Allow for conversation", providers.InteractionScopeConversation),
			denyDecision("Deny", providers.InteractionScopeOnce),
		},
		Context: providers.InteractionContext{
			Tool: "permissions", Workdir: params.Cwd, Reason: stringValue(params.Reason), Detail: permissionSummary(params.Permissions),
		},
		Respond: func(ctx context.Context, response providers.InteractionResponse) error {
			if err := ctx.Err(); err != nil {
				return err
			}
			if response.Cancel || response.Decision == 2 {
				return r.writeInteractionResult(id, denyResult)
			}
			scope := "turn"
			if response.Decision == 1 {
				scope = "session"
			} else if response.Decision != 0 {
				return errors.New("invalid normalized Codex permission response")
			}
			return r.writeInteractionResult(id, map[string]any{
				"permissions": append(json.RawMessage(nil), params.Permissions...),
				"scope":       scope,
			})
		},
	}
	r.relayServerRequest(id, request)
	return nil
}

func validPermissionProfile(raw json.RawMessage) bool {
	value, ok := strictJSONObject(raw, "fileSystem", "network")
	if !ok {
		return false
	}
	if fileSystem, exists := value["fileSystem"]; exists && !isJSONNull(fileSystem) && !validFileSystemPermissions(fileSystem) {
		return false
	}
	if network, exists := value["network"]; exists && !isJSONNull(network) && !validNetworkPermissions(network) {
		return false
	}
	return true
}

func validFileSystemPermissions(raw json.RawMessage) bool {
	value, ok := strictJSONObject(raw, "entries", "globScanMaxDepth", "read", "write")
	if !ok {
		return false
	}
	for _, name := range []string{"read", "write"} {
		if item, exists := value[name]; exists && !isJSONNull(item) {
			var paths []string
			if json.Unmarshal(item, &paths) != nil {
				return false
			}
		}
	}
	if depth, exists := value["globScanMaxDepth"]; exists && !isJSONNull(depth) {
		var number uint64
		if json.Unmarshal(depth, &number) != nil || number == 0 {
			return false
		}
	}
	if entries, exists := value["entries"]; exists && !isJSONNull(entries) {
		var list []json.RawMessage
		if json.Unmarshal(entries, &list) != nil {
			return false
		}
		for _, entry := range list {
			if !validFileSystemEntry(entry) {
				return false
			}
		}
	}
	return true
}

func validNetworkPermissions(raw json.RawMessage) bool {
	value, ok := strictJSONObject(raw, "enabled")
	if !ok {
		return false
	}
	if enabled, exists := value["enabled"]; exists && !isJSONNull(enabled) {
		var flag bool
		return json.Unmarshal(enabled, &flag) == nil
	}
	return true
}

func validFileSystemEntry(raw json.RawMessage) bool {
	value, ok := strictJSONObject(raw, "access", "path")
	if !ok {
		return false
	}
	var access string
	if json.Unmarshal(value["access"], &access) != nil || (access != "read" && access != "write" && access != "deny") {
		return false
	}
	return validFileSystemPath(value["path"])
}

func validFileSystemPath(raw json.RawMessage) bool {
	var tagged map[string]json.RawMessage
	if json.Unmarshal(raw, &tagged) != nil || tagged == nil {
		return false
	}
	var pathType string
	if json.Unmarshal(tagged["type"], &pathType) != nil {
		return false
	}
	switch pathType {
	case "path":
		value, ok := strictJSONObject(raw, "type", "path")
		return ok && validRequiredString(value["path"])
	case "glob_pattern":
		value, ok := strictJSONObject(raw, "type", "pattern")
		return ok && validRequiredString(value["pattern"])
	case "special":
		value, ok := strictJSONObject(raw, "type", "value")
		return ok && validSpecialPath(value["value"])
	default:
		return false
	}
}

func validSpecialPath(raw json.RawMessage) bool {
	var tagged map[string]json.RawMessage
	if json.Unmarshal(raw, &tagged) != nil || tagged == nil {
		return false
	}
	var kind string
	if json.Unmarshal(tagged["kind"], &kind) != nil {
		return false
	}
	switch kind {
	case "root", "minimal", "tmpdir", "slash_tmp":
		_, ok := strictJSONObject(raw, "kind")
		return ok
	case "project_roots":
		value, ok := strictJSONObject(raw, "kind", "subpath")
		return ok && validOptionalString(value["subpath"])
	case "unknown":
		value, ok := strictJSONObject(raw, "kind", "path", "subpath")
		return ok && validRequiredString(value["path"]) && validOptionalString(value["subpath"])
	default:
		return false
	}
}

func strictJSONObject(raw json.RawMessage, allowed ...string) (map[string]json.RawMessage, bool) {
	var value map[string]json.RawMessage
	if len(bytes.TrimSpace(raw)) == 0 || json.Unmarshal(raw, &value) != nil || value == nil {
		return nil, false
	}
	fields := make(map[string]struct{}, len(allowed))
	for _, name := range allowed {
		fields[name] = struct{}{}
	}
	for name := range value {
		if _, ok := fields[name]; !ok {
			return nil, false
		}
	}
	return value, true
}

func validRequiredString(raw json.RawMessage) bool {
	var value string
	return json.Unmarshal(raw, &value) == nil && value != ""
}

func validOptionalString(raw json.RawMessage) bool {
	if len(raw) == 0 || isJSONNull(raw) {
		return true
	}
	var value string
	return json.Unmarshal(raw, &value) == nil
}

func isJSONNull(raw json.RawMessage) bool {
	return bytes.Equal(bytes.TrimSpace(raw), []byte("null"))
}

func permissionSummary(raw json.RawMessage) string {
	var value map[string]json.RawMessage
	if json.Unmarshal(raw, &value) != nil {
		return "Additional permissions"
	}
	parts := make([]string, 0, 2)
	if item, ok := value["fileSystem"]; ok && !bytes.Equal(bytes.TrimSpace(item), []byte("null")) {
		parts = append(parts, "filesystem")
	}
	if item, ok := value["network"]; ok && !bytes.Equal(bytes.TrimSpace(item), []byte("null")) {
		parts = append(parts, "network")
	}
	if len(parts) == 0 {
		return "Additional permissions"
	}
	return strings.Join(parts, " and ") + " access"
}

func boundedDisplay(value string) string {
	return safeDisplay(value)
}

func safeDisplay(value string) string {
	const maximum = 1024
	var display strings.Builder
	display.Grow(min(len(value), maximum))
	for _, character := range value {
		fragment := string(character)
		if unicode.IsControl(character) || unicode.Is(unicode.Bidi_Control, character) {
			switch character {
			case '\n':
				fragment = `\n`
			case '\r':
				fragment = `\r`
			case '\t':
				fragment = `\t`
			default:
				if character <= utf8.RuneSelf {
					fragment = fmt.Sprintf(`\x%02x`, character)
				} else if character <= 0xffff {
					fragment = fmt.Sprintf(`\u%04x`, character)
				} else {
					fragment = fmt.Sprintf(`\U%08x`, character)
				}
			}
		}
		if display.Len()+len(fragment) > maximum {
			break
		}
		display.WriteString(fragment)
	}
	return display.String()
}

func sanitizeInteraction(request providers.Interaction) providers.Interaction {
	request.Title = safeDisplay(request.Title)
	request.Message = safeDisplay(request.Message)
	request.Context.Tool = safeDisplay(request.Context.Tool)
	request.Context.Command = safeDisplay(request.Context.Command)
	request.Context.Workdir = safeDisplay(request.Context.Workdir)
	request.Context.Reason = safeDisplay(request.Context.Reason)
	request.Context.Detail = safeDisplay(request.Context.Detail)
	for index := range request.Decisions {
		request.Decisions[index].Label = safeDisplay(request.Decisions[index].Label)
		request.Decisions[index].Description = safeDisplay(request.Decisions[index].Description)
	}
	for questionIndex := range request.Questions {
		request.Questions[questionIndex].Prompt = safeDisplay(request.Questions[questionIndex].Prompt)
		for optionIndex := range request.Questions[questionIndex].Options {
			option := &request.Questions[questionIndex].Options[optionIndex]
			option.Label = safeDisplay(option.Label)
			option.Description = safeDisplay(option.Description)
		}
	}
	return request
}

type toolUserInputParams struct {
	ThreadID         string                  `json:"threadId"`
	TurnID           string                  `json:"turnId"`
	ItemID           string                  `json:"itemId"`
	AutoResolutionMS *uint64                 `json:"autoResolutionMs"`
	Questions        []toolUserInputQuestion `json:"questions"`
}

type toolUserInputQuestion struct {
	ID       *string                `json:"id"`
	Header   *string                `json:"header"`
	Question *string                `json:"question"`
	IsOther  bool                   `json:"isOther"`
	IsSecret bool                   `json:"isSecret"`
	Options  *[]toolUserInputOption `json:"options"`
}

type toolUserInputOption struct {
	Label       *string `json:"label"`
	Description *string `json:"description"`
}

func (r *Runtime) handleToolUserInput(id, raw json.RawMessage) error {
	var params toolUserInputParams
	if json.Unmarshal(raw, &params) != nil || params.ThreadID == "" || params.TurnID == "" || params.ItemID == "" || len(params.Questions) == 0 || !validToolQuestions(params.Questions) {
		return r.writeRPCError(id, rpcInvalidParams, "Invalid params")
	}
	denyResult := map[string]any{"answers": map[string]any{}}
	if !r.config.Interactions || r.callbacks.Interaction == nil {
		return r.writeRPCResult(id, denyResult)
	}
	for _, question := range params.Questions {
		if question.IsOther && question.Options != nil && len(*question.Options) > 0 {
			return r.writeRPCResult(id, denyResult)
		}
	}
	questions := make([]providers.InteractionQuestion, 0, len(params.Questions))
	for _, native := range params.Questions {
		question := providers.InteractionQuestion{Prompt: *native.Question, Required: true}
		switch {
		case native.IsSecret:
			question.Kind = providers.InteractionQuestionSecret
		case native.Options != nil && len(*native.Options) > 0:
			question.Kind = providers.InteractionQuestionSelect
			for _, option := range *native.Options {
				question.Options = append(question.Options, providers.InteractionOption{Label: *option.Label, Description: *option.Description})
			}
		default:
			question.Kind = providers.InteractionQuestionText
		}
		questions = append(questions, question)
	}
	deadline, err := autoResolutionDeadline(params.AutoResolutionMS)
	if err != nil {
		return r.writeRPCError(id, rpcInvalidParams, "Invalid params")
	}
	title := "Input requested"
	if len(params.Questions) == 1 {
		title = *params.Questions[0].Header
	}
	request := providers.Interaction{
		Kind: providers.InteractionKindQuestion, Title: title, Questions: questions,
		Context:  providers.InteractionContext{Tool: "request-user-input"},
		Deadline: deadline,
		Respond: func(ctx context.Context, response providers.InteractionResponse) error {
			if err := ctx.Err(); err != nil {
				return err
			}
			if response.Cancel {
				return r.writeInteractionResult(id, denyResult)
			}
			answers, err := toolAnswers(params.Questions, response.Answers)
			if err != nil {
				return err
			}
			return r.writeInteractionResult(id, map[string]any{"answers": answers})
		},
	}
	r.relayServerRequest(id, request)
	return nil
}

func validToolQuestions(questions []toolUserInputQuestion) bool {
	seen := make(map[string]struct{}, len(questions))
	for _, question := range questions {
		if question.ID == nil || *question.ID == "" || question.Header == nil || question.Question == nil {
			return false
		}
		if _, ok := seen[*question.ID]; ok {
			return false
		}
		seen[*question.ID] = struct{}{}
		if question.Options != nil {
			for _, option := range *question.Options {
				if option.Label == nil || option.Description == nil {
					return false
				}
			}
		}
	}
	return true
}

func autoResolutionDeadline(milliseconds *uint64) (time.Time, error) {
	if milliseconds == nil {
		return time.Time{}, nil
	}
	maximum := uint64((1<<63 - 1) / int64(time.Millisecond))
	if *milliseconds > maximum {
		return time.Time{}, errors.New("auto-resolution duration overflows")
	}
	return time.Now().Add(time.Duration(*milliseconds) * time.Millisecond), nil
}

func toolAnswers(questions []toolUserInputQuestion, normalized []providers.InteractionAnswer) (map[string]any, error) {
	answers, err := normalizedAnswers(len(questions), normalized)
	if err != nil {
		return nil, err
	}
	result := make(map[string]any, len(questions))
	for index, question := range questions {
		answer, ok := answers[index]
		if !ok {
			return nil, errors.New("missing normalized Codex user-input answer")
		}
		values := append([]string(nil), answer.Values...)
		if question.Options != nil && len(*question.Options) > 0 && !question.IsSecret {
			values = make([]string, 0, len(answer.Options))
			for _, optionIndex := range answer.Options {
				if optionIndex < 0 || optionIndex >= len(*question.Options) {
					return nil, errors.New("invalid normalized Codex user-input option")
				}
				values = append(values, *(*question.Options)[optionIndex].Label)
			}
		}
		if len(values) == 0 {
			return nil, errors.New("empty normalized Codex user-input answer")
		}
		result[*question.ID] = map[string]any{"answers": values}
	}
	return result, nil
}

func normalizedAnswers(questionCount int, normalized []providers.InteractionAnswer) (map[int]providers.InteractionAnswer, error) {
	result := make(map[int]providers.InteractionAnswer, len(normalized))
	for _, answer := range normalized {
		if answer.Question < 0 || answer.Question >= questionCount {
			return nil, errors.New("invalid normalized Codex question")
		}
		if _, duplicate := result[answer.Question]; duplicate {
			return nil, errors.New("duplicate normalized Codex answer")
		}
		result[answer.Question] = answer
	}
	return result, nil
}

type mcpElicitationParams struct {
	ThreadID        string          `json:"threadId"`
	TurnID          *string         `json:"turnId"`
	ServerName      string          `json:"serverName"`
	Mode            string          `json:"mode"`
	Message         *string         `json:"message"`
	RequestedSchema json.RawMessage `json:"requestedSchema"`
	ElicitationID   *string         `json:"elicitationId"`
	URL             *string         `json:"url"`
}

func (r *Runtime) handleMCPElicitation(id, raw json.RawMessage) error {
	var params mcpElicitationParams
	if json.Unmarshal(raw, &params) != nil || params.ThreadID == "" || params.ServerName == "" || params.Message == nil {
		return r.writeRPCError(id, rpcInvalidParams, "Invalid params")
	}
	declineResult := map[string]any{"action": "decline"}
	switch params.Mode {
	case "openai/form":
		if len(bytes.TrimSpace(params.RequestedSchema)) == 0 || !json.Valid(params.RequestedSchema) {
			return r.writeRPCError(id, rpcInvalidParams, "Invalid params")
		}
		return r.writeRPCResult(id, declineResult)
	case "url":
		if params.ElicitationID == nil || *params.ElicitationID == "" || params.URL == nil || *params.URL == "" {
			return r.writeRPCError(id, rpcInvalidParams, "Invalid params")
		}
		if !r.config.Interactions || r.callbacks.Interaction == nil {
			return r.writeRPCResult(id, declineResult)
		}
		request := providers.Interaction{
			Kind:    providers.InteractionKindPermission,
			Title:   params.ServerName,
			Message: *params.Message,
			Decisions: []providers.InteractionDecision{
				allowDecision("Continue", providers.InteractionScopeOnce),
				denyDecision("Decline", providers.InteractionScopeOnce),
			},
			Context: providers.InteractionContext{Tool: "mcp-elicitation", Detail: displayURL(*params.URL)},
			Respond: func(ctx context.Context, response providers.InteractionResponse) error {
				if err := ctx.Err(); err != nil {
					return err
				}
				action := "decline"
				if !response.Cancel && response.Decision == 0 {
					action = "accept"
				} else if !response.Cancel && response.Decision != 1 {
					return errors.New("invalid normalized Codex MCP URL response")
				}
				return r.writeInteractionResult(id, map[string]any{"action": action})
			},
		}
		r.relayServerRequest(id, request)
		return nil
	case "form":
		fields, questions, err := parseMCPForm(params.RequestedSchema)
		if err != nil {
			return r.writeRPCError(id, rpcInvalidParams, "Invalid params")
		}
		if !r.config.Interactions || r.callbacks.Interaction == nil {
			return r.writeRPCResult(id, declineResult)
		}
		request := providers.Interaction{
			Kind: providers.InteractionKindForm, Title: params.ServerName, Message: *params.Message,
			Questions: questions,
			Context:   providers.InteractionContext{Tool: "mcp-elicitation"},
			Validate: func(response providers.InteractionResponse) error {
				if response.Cancel {
					return nil
				}
				_, err := mcpFormContent(fields, response.Answers)
				return err
			},
			Respond: func(ctx context.Context, response providers.InteractionResponse) error {
				if err := ctx.Err(); err != nil {
					return err
				}
				if response.Cancel {
					return r.writeInteractionResult(id, declineResult)
				}
				content, err := mcpFormContent(fields, response.Answers)
				if err != nil {
					return err
				}
				return r.writeInteractionResult(id, map[string]any{"action": "accept", "content": content})
			},
		}
		r.relayServerRequest(id, request)
		return nil
	default:
		return r.writeRPCError(id, rpcInvalidParams, "Invalid params")
	}
}

type mcpFormSchema struct {
	Schema     *string                    `json:"$schema"`
	Type       string                     `json:"type"`
	Required   []string                   `json:"required"`
	Properties map[string]json.RawMessage `json:"properties"`
}

type mcpPropertySchema struct {
	Type        string           `json:"type"`
	Title       *string          `json:"title"`
	Description *string          `json:"description"`
	Default     json.RawMessage  `json:"default"`
	Format      *string          `json:"format"`
	Minimum     *float64         `json:"minimum"`
	Maximum     *float64         `json:"maximum"`
	MinLength   *uint32          `json:"minLength"`
	MaxLength   *uint32          `json:"maxLength"`
	MinItems    *uint64          `json:"minItems"`
	MaxItems    *uint64          `json:"maxItems"`
	Enum        []string         `json:"enum"`
	EnumNames   []string         `json:"enumNames"`
	OneOf       []mcpConstOption `json:"oneOf"`
	Items       json.RawMessage  `json:"items"`
}

type mcpConstOption struct {
	Const *string `json:"const"`
	Title *string `json:"title"`
}

type mcpFormField struct {
	name      string
	kind      providers.InteractionQuestionKind
	valueType string
	required  bool
	options   []string
	format    string
	minimum   *float64
	maximum   *float64
	minLength *uint32
	maxLength *uint32
	minItems  *uint64
	maxItems  *uint64
}

func parseMCPForm(raw json.RawMessage) ([]mcpFormField, []providers.InteractionQuestion, error) {
	var schema mcpFormSchema
	if decodeStrict(raw, &schema) != nil || schema.Type != "object" || schema.Properties == nil {
		return nil, nil, errors.New("invalid MCP form schema")
	}
	required := make(map[string]struct{}, len(schema.Required))
	for _, name := range schema.Required {
		if _, ok := schema.Properties[name]; !ok {
			return nil, nil, errors.New("MCP form requires unknown property")
		}
		if _, duplicate := required[name]; duplicate {
			return nil, nil, errors.New("MCP form repeats required property")
		}
		required[name] = struct{}{}
	}
	names := make([]string, 0, len(schema.Properties))
	for name := range schema.Properties {
		names = append(names, name)
	}
	sort.Strings(names)
	fields := make([]mcpFormField, 0, len(names))
	questions := make([]providers.InteractionQuestion, 0, len(names))
	for _, name := range names {
		field, question, err := parseMCPProperty(name, schema.Properties[name])
		if err != nil {
			return nil, nil, err
		}
		_, field.required = required[name]
		question.Required = field.required
		fields = append(fields, field)
		questions = append(questions, question)
	}
	return fields, questions, nil
}

func parseMCPProperty(name string, raw json.RawMessage) (mcpFormField, providers.InteractionQuestion, error) {
	var schema mcpPropertySchema
	if decodeStrict(raw, &schema) != nil || schema.Type == "" {
		return mcpFormField{}, providers.InteractionQuestion{}, errors.New("invalid MCP form property")
	}
	var fields map[string]json.RawMessage
	if json.Unmarshal(raw, &fields) != nil {
		return mcpFormField{}, providers.InteractionQuestion{}, errors.New("invalid MCP form property")
	}
	prompt := name
	if schema.Title != nil && *schema.Title != "" {
		prompt = *schema.Title
	}
	field := mcpFormField{
		name: name, valueType: schema.Type, minimum: schema.Minimum, maximum: schema.Maximum,
		minLength: schema.MinLength, maxLength: schema.MaxLength,
		minItems: schema.MinItems, maxItems: schema.MaxItems,
	}
	if schema.Format != nil {
		field.format = *schema.Format
	}
	question := providers.InteractionQuestion{Prompt: prompt}
	switch schema.Type {
	case "boolean":
		if !onlyJSONFields(fields, "type", "title", "description", "default") || !validMCPDefault(schema.Default, "boolean", nil) {
			return mcpFormField{}, providers.InteractionQuestion{}, errors.New("invalid MCP boolean property")
		}
		field.kind, question.Kind = providers.InteractionQuestionConfirm, providers.InteractionQuestionConfirm
	case "number", "integer":
		if !onlyJSONFields(fields, "type", "title", "description", "default", "minimum", "maximum") || !validMCPBounds(schema.Minimum, schema.Maximum) || !validMCPDefault(schema.Default, schema.Type, nil) {
			return mcpFormField{}, providers.InteractionQuestion{}, errors.New("invalid MCP numeric property")
		}
		field.kind, question.Kind = providers.InteractionQuestionText, providers.InteractionQuestionText
	case "string":
		if field.format != "" && field.format != "email" && field.format != "uri" && field.format != "date" && field.format != "date-time" {
			return mcpFormField{}, providers.InteractionQuestion{}, errors.New("unsupported MCP string format")
		}
		hasEnum := hasJSONField(fields, "enum")
		hasOneOf := hasJSONField(fields, "oneOf")
		if hasEnum && hasOneOf {
			return mcpFormField{}, providers.InteractionQuestion{}, errors.New("ambiguous MCP selection property")
		}
		switch {
		case hasEnum:
			if !onlyJSONFields(fields, "type", "title", "description", "default", "enum", "enumNames") || len(schema.Enum) == 0 {
				return mcpFormField{}, providers.InteractionQuestion{}, errors.New("invalid MCP enum property")
			}
		case hasOneOf:
			if !onlyJSONFields(fields, "type", "title", "description", "default", "oneOf") || len(schema.OneOf) == 0 {
				return mcpFormField{}, providers.InteractionQuestion{}, errors.New("invalid MCP titled enum property")
			}
		default:
			if !onlyJSONFields(fields, "type", "title", "description", "default", "format", "minLength", "maxLength") || !validMCPLengths(schema.MinLength, schema.MaxLength) {
				return mcpFormField{}, providers.InteractionQuestion{}, errors.New("invalid MCP string property")
			}
		}
		values, options, err := mcpEnumOptions(schema.Enum, schema.EnumNames, schema.OneOf)
		if err != nil {
			return mcpFormField{}, providers.InteractionQuestion{}, err
		}
		if !validMCPDefault(schema.Default, "string", values) {
			return mcpFormField{}, providers.InteractionQuestion{}, errors.New("invalid MCP string default")
		}
		if len(values) == 0 {
			field.kind, question.Kind = providers.InteractionQuestionText, providers.InteractionQuestionText
		} else {
			field.kind, field.options, question.Kind, question.Options = providers.InteractionQuestionSelect, values, providers.InteractionQuestionSelect, options
		}
	case "array":
		if !onlyJSONFields(fields, "type", "title", "description", "default", "items", "minItems", "maxItems") || !validMCPItemBounds(schema.MinItems, schema.MaxItems) {
			return mcpFormField{}, providers.InteractionQuestion{}, errors.New("invalid MCP multi-select property")
		}
		values, options, err := mcpArrayOptions(schema.Items)
		if err != nil || len(values) == 0 {
			return mcpFormField{}, providers.InteractionQuestion{}, errors.New("invalid MCP multi-select options")
		}
		if !validMCPArrayDefault(schema.Default, values) {
			return mcpFormField{}, providers.InteractionQuestion{}, errors.New("invalid MCP multi-select default")
		}
		field.kind, field.options, question.Kind, question.Options = providers.InteractionQuestionMultiSelect, values, providers.InteractionQuestionMultiSelect, options
	default:
		return mcpFormField{}, providers.InteractionQuestion{}, errors.New("unsupported MCP form property")
	}
	return field, question, nil
}

func decodeStrict(raw json.RawMessage, value any) error {
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(value); err != nil {
		return err
	}
	if err := decoder.Decode(&struct{}{}); !errors.Is(err, io.EOF) {
		return errors.New("JSON value contains trailing data")
	}
	return nil
}

func onlyJSONFields(fields map[string]json.RawMessage, allowed ...string) bool {
	allowedFields := make(map[string]struct{}, len(allowed))
	for _, name := range allowed {
		allowedFields[name] = struct{}{}
	}
	for name := range fields {
		if _, ok := allowedFields[name]; !ok {
			return false
		}
	}
	return true
}

func hasJSONField(fields map[string]json.RawMessage, name string) bool {
	_, ok := fields[name]
	return ok
}

func validMCPBounds(minimum, maximum *float64) bool {
	return minimum == nil || maximum == nil || *minimum <= *maximum
}

func validMCPLengths(minimum, maximum *uint32) bool {
	return minimum == nil || maximum == nil || *minimum <= *maximum
}

func validMCPItemBounds(minimum, maximum *uint64) bool {
	return minimum == nil || maximum == nil || *minimum <= *maximum
}

func validMCPDefault(raw json.RawMessage, valueType string, options []string) bool {
	if len(raw) == 0 || isJSONNull(raw) {
		return true
	}
	var value string
	switch valueType {
	case "boolean":
		var value bool
		return json.Unmarshal(raw, &value) == nil
	case "integer":
		var value int64
		return json.Unmarshal(raw, &value) == nil
	case "number":
		var value float64
		return json.Unmarshal(raw, &value) == nil && !math.IsNaN(value) && !math.IsInf(value, 0)
	case "string":
		if json.Unmarshal(raw, &value) != nil {
			return false
		}
		return len(options) == 0 || slicesContain(options, value)
	default:
		return false
	}
}

func validMCPArrayDefault(raw json.RawMessage, options []string) bool {
	if len(raw) == 0 || isJSONNull(raw) {
		return true
	}
	var values []string
	if json.Unmarshal(raw, &values) != nil {
		return false
	}
	for _, value := range values {
		if !slicesContain(options, value) {
			return false
		}
	}
	return true
}

func slicesContain(values []string, wanted string) bool {
	for _, value := range values {
		if value == wanted {
			return true
		}
	}
	return false
}

func mcpArrayOptions(raw json.RawMessage) ([]string, []providers.InteractionOption, error) {
	if len(bytes.TrimSpace(raw)) == 0 || isJSONNull(raw) {
		return nil, nil, errors.New("missing MCP multi-select items")
	}
	var fields map[string]json.RawMessage
	if json.Unmarshal(raw, &fields) != nil {
		return nil, nil, errors.New("invalid MCP multi-select items")
	}
	if hasJSONField(fields, "enum") {
		var items struct {
			Type string   `json:"type"`
			Enum []string `json:"enum"`
		}
		if decodeStrict(raw, &items) != nil || items.Type != "string" || len(items.Enum) == 0 {
			return nil, nil, errors.New("invalid MCP multi-select enum")
		}
		return mcpEnumOptions(items.Enum, nil, nil)
	}
	var items struct {
		AnyOf []mcpConstOption `json:"anyOf"`
	}
	if decodeStrict(raw, &items) != nil || len(items.AnyOf) == 0 {
		return nil, nil, errors.New("invalid titled MCP multi-select enum")
	}
	return mcpEnumOptions(nil, nil, items.AnyOf)
}

func mcpEnumOptions(values, names []string, titled []mcpConstOption) ([]string, []providers.InteractionOption, error) {
	if len(titled) > 0 {
		values = make([]string, 0, len(titled))
		names = make([]string, 0, len(titled))
		for _, option := range titled {
			if option.Const == nil || option.Title == nil {
				return nil, nil, errors.New("invalid titled MCP enum option")
			}
			values = append(values, *option.Const)
			names = append(names, *option.Title)
		}
	}
	if len(values) == 0 {
		return nil, nil, nil
	}
	if len(names) != 0 && len(names) != len(values) {
		return nil, nil, errors.New("invalid MCP enum labels")
	}
	options := make([]providers.InteractionOption, 0, len(values))
	for index, value := range values {
		label := value
		if len(names) != 0 {
			label = names[index]
		}
		options = append(options, providers.InteractionOption{Label: label})
	}
	return values, options, nil
}

func mcpFormContent(fields []mcpFormField, normalized []providers.InteractionAnswer) (map[string]any, error) {
	answers, err := normalizedAnswers(len(fields), normalized)
	if err != nil {
		return nil, err
	}
	content := make(map[string]any, len(answers))
	for index, field := range fields {
		answer, ok := answers[index]
		if !ok {
			if field.required {
				return nil, errors.New("missing required normalized MCP answer")
			}
			continue
		}
		switch field.kind {
		case providers.InteractionQuestionConfirm:
			if len(answer.Values) != 1 {
				return nil, errors.New("invalid normalized MCP confirmation")
			}
			value, err := strconv.ParseBool(answer.Values[0])
			if err != nil {
				return nil, errors.New("invalid normalized MCP confirmation")
			}
			content[field.name] = value
		case providers.InteractionQuestionText:
			if len(answer.Values) != 1 {
				return nil, errors.New("invalid normalized MCP text answer")
			}
			value := answer.Values[0]
			if err := validateMCPText(field, value); err != nil {
				return nil, err
			}
			switch field.valueType {
			case "integer":
				integer, err := strconv.ParseInt(value, 10, 64)
				if err != nil {
					return nil, errors.New("invalid normalized MCP integer")
				}
				content[field.name] = integer
			case "number":
				number, err := strconv.ParseFloat(value, 64)
				if err != nil {
					return nil, errors.New("invalid normalized MCP number")
				}
				content[field.name] = number
			default:
				content[field.name] = value
			}
		case providers.InteractionQuestionSelect:
			if len(answer.Options) != 1 || answer.Options[0] < 0 || answer.Options[0] >= len(field.options) {
				return nil, errors.New("invalid normalized MCP selection")
			}
			content[field.name] = field.options[answer.Options[0]]
		case providers.InteractionQuestionMultiSelect:
			if field.minItems != nil && uint64(len(answer.Options)) < *field.minItems {
				return nil, errors.New("MCP multi-selection has too few values")
			}
			if field.maxItems != nil && uint64(len(answer.Options)) > *field.maxItems {
				return nil, errors.New("MCP multi-selection has too many values")
			}
			values := make([]string, 0, len(answer.Options))
			for _, option := range answer.Options {
				if option < 0 || option >= len(field.options) {
					return nil, errors.New("invalid normalized MCP multi-selection")
				}
				values = append(values, field.options[option])
			}
			content[field.name] = values
		default:
			return nil, errors.New("unsupported normalized MCP answer")
		}
	}
	return content, nil
}

func validateMCPText(field mcpFormField, value string) error {
	switch field.valueType {
	case "string":
		length := uint64(utf8.RuneCountInString(value))
		if field.minLength != nil && length < uint64(*field.minLength) {
			return errors.New("MCP text answer is too short")
		}
		if field.maxLength != nil && length > uint64(*field.maxLength) {
			return errors.New("MCP text answer is too long")
		}
		switch field.format {
		case "":
			return nil
		case "email":
			address, err := mail.ParseAddress(value)
			if err != nil || address.Address != value {
				return errors.New("MCP text answer is not an email")
			}
		case "uri":
			parsed, err := url.ParseRequestURI(value)
			if err != nil || parsed.Scheme == "" {
				return errors.New("MCP text answer is not a URI")
			}
		case "date":
			if _, err := time.Parse("2006-01-02", value); err != nil {
				return errors.New("MCP text answer is not a date")
			}
		case "date-time":
			if _, err := time.Parse(time.RFC3339, value); err != nil {
				return errors.New("MCP text answer is not a date-time")
			}
		}
		return nil
	case "integer":
		number, err := strconv.ParseInt(value, 10, 64)
		if err != nil {
			return errors.New("MCP answer is not an integer")
		}
		return validateMCPNumber(field, float64(number))
	case "number":
		number, err := strconv.ParseFloat(value, 64)
		if err != nil || math.IsNaN(number) || math.IsInf(number, 0) {
			return errors.New("MCP answer is not a number")
		}
		return validateMCPNumber(field, number)
	default:
		return errors.New("unsupported MCP text answer")
	}
}

func validateMCPNumber(field mcpFormField, number float64) error {
	if field.minimum != nil && number < *field.minimum {
		return errors.New("MCP numeric answer is below its minimum")
	}
	if field.maximum != nil && number > *field.maximum {
		return errors.New("MCP numeric answer exceeds its maximum")
	}
	return nil
}

func displayURL(raw string) string {
	parsed, err := url.Parse(raw)
	if err != nil {
		return "External URL"
	}
	parsed.User = nil
	parsed.RawQuery = ""
	parsed.Fragment = ""
	return safeDisplay(parsed.String())
}

func requestKey(id json.RawMessage) string {
	return string(bytes.TrimSpace(id))
}

func (r *Runtime) relayServerRequest(id json.RawMessage, interaction providers.Interaction) {
	interaction = sanitizeInteraction(interaction)
	request := &serverRequest{state: serverRequestPending, terminalDone: make(chan struct{})}
	nativeRespond := interaction.Respond
	interaction.Respond = func(ctx context.Context, response providers.InteractionResponse) error {
		claimed, terminalDone := request.claimResponse()
		if !claimed {
			return waitForServerRequestTerminal(ctx, terminalDone)
		}
		err := nativeRespond(ctx, response)
		if err == nil {
			request.finishResponse()
			r.forgetServerRequest(id, request)
		}
		return err
	}
	if !r.trackServerRequest(id, request) {
		return
	}
	handle := r.callbacks.Interaction(interaction)
	request.setHandle(handle)
}

func (r *Runtime) trackServerRequest(id json.RawMessage, request *serverRequest) bool {
	r.mu.Lock()
	if r.settled {
		r.mu.Unlock()
		request.cancel()
		return false
	}
	previous := r.requests[requestKey(id)]
	r.requests[requestKey(id)] = request
	r.mu.Unlock()
	if previous != nil {
		previous.cancel()
	}
	return true
}

func (r *Runtime) forgetServerRequest(id json.RawMessage, request *serverRequest) {
	r.mu.Lock()
	if r.requests[requestKey(id)] == request {
		delete(r.requests, requestKey(id))
	}
	r.mu.Unlock()
}

func (r *Runtime) resolveServerRequest(params json.RawMessage) {
	var event struct {
		RequestID json.RawMessage `json:"requestId"`
	}
	if json.Unmarshal(params, &event) != nil || !validServerRequestID(event.RequestID) {
		return
	}
	r.mu.Lock()
	request := r.requests[requestKey(event.RequestID)]
	delete(r.requests, requestKey(event.RequestID))
	r.mu.Unlock()
	if request != nil {
		request.resolveNative()
	}
}

type serverRequestState uint8

const (
	serverRequestPending serverRequestState = iota
	serverRequestResponding
	serverRequestResponded
	serverRequestResolved
	serverRequestCanceled
	serverRequestFailed
)

type serverRequest struct {
	mu           sync.Mutex
	state        serverRequestState
	handle       providers.InteractionHandle
	terminalDone chan struct{}
	err          error
}

func (r *serverRequest) setHandle(handle providers.InteractionHandle) {
	if handle == nil {
		handle = noopInteractionHandle{}
	}
	r.mu.Lock()
	r.handle = handle
	state := r.state
	err := r.err
	r.mu.Unlock()
	switch state {
	case serverRequestResolved:
		handle.Resolve()
	case serverRequestCanceled:
		handle.Cancel()
	case serverRequestFailed:
		handle.Fail(err)
	}
	if state == serverRequestResolved || state == serverRequestCanceled || state == serverRequestFailed {
		close(r.terminalDone)
	}
}

func (r *serverRequest) claimResponse() (bool, <-chan struct{}) {
	r.mu.Lock()
	defer r.mu.Unlock()
	switch r.state {
	case serverRequestPending:
		r.state = serverRequestResponding
		return true, nil
	case serverRequestResolved, serverRequestCanceled, serverRequestFailed:
		return false, r.terminalDone
	default:
		return false, nil
	}
}

func waitForServerRequestTerminal(_ context.Context, terminalDone <-chan struct{}) error {
	if terminalDone == nil {
		return nil
	}
	<-terminalDone
	return providers.ErrInteractionClosed
}

func (r *serverRequest) finishResponse() {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.state == serverRequestResponding {
		r.state = serverRequestResponded
	}
}

func (r *serverRequest) resolveNative() {
	r.mu.Lock()
	if r.state != serverRequestPending {
		r.mu.Unlock()
		return
	}
	r.state = serverRequestResolved
	handle := r.handle
	r.mu.Unlock()
	if handle != nil {
		handle.Resolve()
		close(r.terminalDone)
	}
}

func (r *serverRequest) cancel() {
	r.settle(serverRequestCanceled, nil)
}

func (r *serverRequest) fail(err error) {
	r.settle(serverRequestFailed, err)
}

func (r *serverRequest) settle(state serverRequestState, err error) {
	r.mu.Lock()
	if r.state == serverRequestResponded || r.state == serverRequestResolved || r.state == serverRequestCanceled || r.state == serverRequestFailed {
		r.mu.Unlock()
		return
	}
	r.state = state
	r.err = err
	handle := r.handle
	r.mu.Unlock()
	if handle == nil {
		return
	}
	if state == serverRequestFailed {
		handle.Fail(err)
	} else {
		handle.Cancel()
	}
	close(r.terminalDone)
}

type noopInteractionHandle struct{}

func (noopInteractionHandle) Resolve()   {}
func (noopInteractionHandle) Cancel()    {}
func (noopInteractionHandle) Fail(error) {}

func (r *Runtime) writeRPCResult(id json.RawMessage, result any) error {
	return r.write(map[string]any{"id": append(json.RawMessage(nil), id...), "result": result})
}

func (r *Runtime) writeInteractionResult(id json.RawMessage, result any) error {
	err := r.writeRPCResult(id, result)
	if err != nil {
		r.fail(fmt.Errorf("write Codex interaction response: %w", err))
	}
	return err
}

func (r *Runtime) writeRPCError(id json.RawMessage, code int, message string) error {
	return r.write(map[string]any{
		"id":    append(json.RawMessage(nil), id...),
		"error": map[string]any{"code": code, "message": message},
	})
}
