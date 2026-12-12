package a3

import "encoding/json"

// SessionEntry identifies one node of an agent's persistent conversation tree.
// Kind is provider-native because extensions may introduce additional entry types.
type SessionEntry struct {
	ID       string `json:"id"`
	ParentID string `json:"parentId"`
	Kind     string `json:"kind"`
	Role     string `json:"role"`
	Text     string `json:"text"`
}

// SessionTreeEvent reports entries read before or after a native session operation.
type SessionTreeEvent struct {
	LeafID  string         `json:"leafId"`
	Entries []SessionEntry `json:"entries"`
}

func (SessionTreeEvent) streamEvent() {}

func (r *Conversation) appendSessionTree(raw json.RawMessage) {
	var listing struct {
		LeafID  string `json:"leafId"`
		Entries []struct {
			ID       string `json:"id"`
			ParentID string `json:"parentId"`
			Type     string `json:"type"`
			Message  struct {
				Role    string          `json:"role"`
				Content json.RawMessage `json:"content"`
			} `json:"message"`
		} `json:"entries"`
	}
	if err := json.Unmarshal(raw, &listing); err != nil {
		r.setProtocolError(err)
		return
	}
	event := SessionTreeEvent{LeafID: listing.LeafID}
	for _, entry := range listing.Entries {
		var text string
		if len(entry.Message.Content) > 0 {
			if entry.Message.Content[0] == '"' {
				if err := json.Unmarshal(entry.Message.Content, &text); err != nil {
					r.setProtocolError(err)
					return
				}
			} else {
				var blocks []struct {
					Type string
					Text string
				}
				if err := json.Unmarshal(entry.Message.Content, &blocks); err != nil {
					r.setProtocolError(err)
					return
				}
				for _, block := range blocks {
					if block.Type == "text" {
						text += block.Text
					}
				}
			}
		}
		event.Entries = append(event.Entries, SessionEntry{ID: entry.ID, ParentID: entry.ParentID, Kind: entry.Type, Role: entry.Message.Role, Text: text})
	}
	r.appendSimpleStreamEvent(event)
}
