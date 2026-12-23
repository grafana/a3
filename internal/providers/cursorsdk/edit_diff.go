package cursorsdk

import (
	"encoding/json"
	"strings"

	"github.com/grafana/a3/internal/providers"
)

// editResultDiff is the diff of a finished Cursor edit or write, from its
// result's diffString.
func editResultDiff(path string, result *toolResult) string {
	if result == nil || result.Status != "success" {
		return ""
	}
	var value struct {
		DiffString string `json:"diffString"`
	}
	if json.Unmarshal(result.Value, &value) != nil || strings.TrimSpace(value.DiffString) == "" {
		return ""
	}
	return providers.Bounded(providers.UpdatedFileDiff(path, value.DiffString))
}
