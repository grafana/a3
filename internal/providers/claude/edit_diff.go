package claude

import "github.com/grafana/a3/internal/providers"

// editDiff is the diff of a Claude Code Edit, MultiEdit or Write call, from
// its whole input: the activity's detail keeps only the start of the input.
// It is empty for another tool, and for an edit of every place of the old
// text, which changes an unknown number of places.
func editDiff(name string, input map[string]any) string {
	path := firstString(input, "file_path")
	if path == "" {
		return ""
	}
	switch name {
	case "Edit":
		if input["replace_all"] == true {
			return ""
		}
		return providers.Bounded(providers.EditDiff(path, [2]string{stringInput(input, "old_string"), stringInput(input, "new_string")}))
	case "MultiEdit":
		raw, _ := input["edits"].([]any)
		edits := make([][2]string, 0, len(raw))
		for _, item := range raw {
			edit, ok := item.(map[string]any)
			if !ok || edit["replace_all"] == true {
				return ""
			}
			edits = append(edits, [2]string{stringInput(edit, "old_string"), stringInput(edit, "new_string")})
		}
		if len(edits) == 0 {
			return ""
		}
		return providers.Bounded(providers.EditDiff(path, edits...))
	case "Write":
		return providers.Bounded(providers.AddedFileDiff(path, stringInput(input, "content")))
	}
	return ""
}

func stringInput(input map[string]any, key string) string {
	value, _ := input[key].(string)
	return value
}
