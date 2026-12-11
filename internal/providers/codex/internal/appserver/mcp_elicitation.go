package codexapp

// Codex asks through an MCP form elicitation before it calls a user MCP server's tool
// (`_meta.codex_approval_kind` "mcp_tool_call"), and a server can ask for a form of its
// own. As the reference app, a3 shows a form elicitation as an approval and builds the
// form's answer from its defaults; a url elicitation, which needs a browser, is
// cancelled.

import (
	"encoding/json"
	"errors"
	"fmt"
)

type mcpElicitationRequest struct {
	ServerName      string          `json:"serverName"`
	ThreadID        string          `json:"threadId"`
	Mode            string          `json:"mode"`
	Message         string          `json:"message"`
	RequestedSchema json.RawMessage `json:"requestedSchema"`
	Meta            struct {
		ApprovalKind string `json:"codex_approval_kind"`
		// Persist is "session", "always" or both: how long an approval may
		// last.
		Persist  json.RawMessage `json:"persist"`
		ToolName string          `json:"tool_name"`
	} `json:"_meta"`
}

// mcpElicitationForm is the part of a form's schema that its answer needs.
type mcpElicitationForm struct {
	Properties map[string]struct {
		Default json.RawMessage `json:"default"`
	} `json:"properties"`
	Required []string `json:"required"`
}

const mcpToolCallApproval = "mcp_tool_call"

// persistScopes are the `_meta.persist` answers of the lasting approvals.
var persistScopes = map[string]string{"acceptForSession": "session", "acceptAlways": "always"}

func (r *Runtime) handleMCPElicitation(id, raw json.RawMessage) {
	var request mcpElicitationRequest
	if err := json.Unmarshal(raw, &request); err != nil {
		r.fail(errors.New("decode codex MCP elicitation request"))
		return
	}
	content, answerable := request.formContent()
	if !answerable {
		if err := r.writeResponse(id, map[string]string{"action": "cancel"}); err != nil {
			r.fail(fmt.Errorf("write codex MCP elicitation response: %w", err))
		}
		return
	}
	persist := request.persistence()
	choices := []Choice{{ID: "accept", Label: "Allow", PermissionEffect: "allow_once"}}
	if persist["session"] {
		choices = append(choices, Choice{ID: "acceptForSession", Label: "Allow for session", PermissionEffect: "allow_session"})
	}
	if persist["always"] {
		choices = append(choices, Choice{ID: "acceptAlways", Label: "Always allow", PermissionEffect: "allow_always"})
	}
	choices = append(choices, Choice{ID: "decline", Label: "Deny", PermissionEffect: "deny_once"}, Choice{ID: "cancel", Label: "Cancel"})
	response := r.newApprovalResponse(id, func(response Response) error {
		selected, err := selectedApprovalChoice(response)
		if err != nil {
			return err
		}
		answer := map[string]any{"action": selected}
		switch selected {
		case "decline", "cancel":
		case "accept", "acceptForSession", "acceptAlways":
			answer["action"] = "accept"
			if content != nil {
				answer["content"] = content
			}
			if scope := persistScopes[selected]; scope != "" {
				answer["_meta"] = map[string]string{"persist": scope}
			}
		default:
			return fmt.Errorf("%w: unsupported choice %q", ErrInvalidInteractionResponse, selected)
		}
		return r.writeResponse(id, answer)
	})
	title := "Approve MCP request"
	if request.Meta.ApprovalKind == mcpToolCallApproval {
		title = "Approve MCP tool"
	}
	r.publishInteraction(Interaction{
		ID:       "mcp-elicitation:" + serverRequestKey(id),
		ThreadID: r.publicThreadID(request.ThreadID),
		Kind:     "permission",
		Title:    title,
		Prompt:   firstInteractionText(request.Message, request.ServerName+" "+request.Meta.ToolName),
		Choices:  choices,
		Canceled: response.canceled,
		Respond:  response.send,
	})
}

// formContent is the answer of a form elicitation, from its fields'
// defaults, and false when the request cannot be answered here: a url
// elicitation, or a form with a required field that has no default.
func (r mcpElicitationRequest) formContent() (map[string]json.RawMessage, bool) {
	if r.Mode == "url" {
		return nil, false
	}
	var form mcpElicitationForm
	if len(r.RequestedSchema) == 0 || json.Unmarshal(r.RequestedSchema, &form) != nil || len(form.Properties) == 0 {
		return nil, true
	}
	content := map[string]json.RawMessage{}
	for key, field := range form.Properties {
		if len(field.Default) > 0 && string(field.Default) != "null" {
			content[key] = field.Default
		}
	}
	for _, key := range form.Required {
		if _, ok := content[key]; !ok {
			return nil, false
		}
	}
	return content, true
}

// persistence is how long Codex lets an approval last.
func (r mcpElicitationRequest) persistence() map[string]bool {
	var values []string
	var one string
	if json.Unmarshal(r.Meta.Persist, &one) == nil {
		values = []string{one}
	} else {
		_ = json.Unmarshal(r.Meta.Persist, &values)
	}
	persist := map[string]bool{}
	for _, value := range values {
		persist[value] = true
	}
	return persist
}
