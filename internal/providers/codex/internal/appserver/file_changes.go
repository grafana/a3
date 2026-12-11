package codexapp

import (
	"encoding/json"
	"strings"

	"github.com/grafana/a3/internal/providers"
)

// fileUpdateChange is one file of a fileChange item: Codex's diff is the
// file's content for an added or deleted file, and hunks for an update.
type fileUpdateChange struct {
	Path string         `json:"path"`
	Kind fileChangeKind `json:"kind"`
	Diff string         `json:"diff"`
}

// changesDiff is the unified diff of a fileChange item's files.
func changesDiff(changes []fileUpdateChange) string {
	var b strings.Builder
	for _, change := range changes {
		switch change.Kind.Type {
		case "add":
			b.WriteString(providers.AddedFileDiff(change.Path, change.Diff))
		case "delete":
			b.WriteString(providers.DeletedFileDiff(change.Path, change.Diff))
		default:
			if strings.HasPrefix(strings.TrimSpace(change.Diff), "@@") {
				b.WriteString(providers.UpdatedFileDiff(change.Path, change.Diff))
			}
		}
	}
	return providers.Bounded(b.String())
}

type fileChangeKind struct{ Type string }

func (k *fileChangeKind) UnmarshalJSON(raw []byte) error {
	if len(raw) > 0 && raw[0] == '"' {
		return json.Unmarshal(raw, &k.Type)
	}
	type shape fileChangeKind
	return json.Unmarshal(raw, (*shape)(k))
}
