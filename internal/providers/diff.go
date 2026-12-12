package providers

import (
	"fmt"
	"strings"
)

// The unified diffs of file changes: the activity of a file change carries
// one, so a client can show what one step changed. Each file starts with its
// "--- " and "+++ " lines, then its "@@" hunks.
//

// MaxFileDiffBytes bounds the diff of one activity. A longer diff is left out:
// the client then shows the step without it.
const MaxFileDiffBytes = 40 << 10

// maxDiffCells bounds the line comparison of an edit, old lines times new
// lines. A larger edit shows all its old lines removed and its new lines
// added.
const maxDiffCells = 4_000_000

// AddedFileDiff is the diff of a new file with content.
func AddedFileDiff(path, content string) string {
	lines := splitLines(content)
	return fileHeader("/dev/null", "b/"+path) + hunk(0, 0, 1, len(lines), linesWith('+', lines))
}

// DeletedFileDiff is the diff of a deleted file that had content.
func DeletedFileDiff(path, content string) string {
	lines := splitLines(content)
	return fileHeader("a/"+path, "/dev/null") + hunk(1, len(lines), 0, 0, linesWith('-', lines))
}

// UpdatedFileDiff puts the file header before hunks that have none, as
// Codex's unified diffs of an update.
func UpdatedFileDiff(path, hunks string) string {
	hunks = strings.TrimRight(hunks, "\n")
	if strings.HasPrefix(hunks, "--- ") {
		return hunks + "\n"
	}
	return fileHeader("a/"+path, "b/"+path) + hunks + "\n"
}

// EditDiff is the diff of a string replacement in path, from the old text to
// the new text, as Claude Code's Edit takes them. The provider does not say
// where in the file the text is, so the hunk counts lines from the edit's
// first line.
func EditDiff(path string, edits ...[2]string) string {
	var b strings.Builder
	b.WriteString(fileHeader("a/"+path, "b/"+path))
	for _, edit := range edits {
		oldLines, newLines := splitLines(edit[0]), splitLines(edit[1])
		body := lineDiff(oldLines, newLines)
		b.WriteString(hunk(1, len(oldLines), 1, len(newLines), body))
	}
	return b.String()
}

// Bounded returns diff, or "" when it is longer than MaxFileDiffBytes.
func Bounded(diff string) string {
	if len(diff) > MaxFileDiffBytes {
		return ""
	}
	return diff
}

func fileHeader(from, to string) string {
	return "--- " + from + "\n+++ " + to + "\n"
}

func hunk(oldStart, oldCount, newStart, newCount int, body []string) string {
	if len(body) == 0 {
		return ""
	}
	return fmt.Sprintf("@@ -%d,%d +%d,%d @@\n", oldStart, oldCount, newStart, newCount) + strings.Join(body, "\n") + "\n"
}

func splitLines(text string) []string {
	if text == "" {
		return nil
	}
	return strings.Split(strings.TrimSuffix(strings.ReplaceAll(text, "\r\n", "\n"), "\n"), "\n")
}

func linesWith(prefix byte, lines []string) []string {
	out := make([]string, len(lines))
	for i, line := range lines {
		out[i] = string(prefix) + line
	}
	return out
}

// lineDiff aligns the lines with their longest common subsequence: kept lines
// are context, the others removed or added.
func lineDiff(a, b []string) []string {
	if len(a)*len(b) > maxDiffCells {
		return append(linesWith('-', a), linesWith('+', b)...)
	}
	// common[i][j] is the longest common subsequence of a[i:] and b[j:].
	common := make([][]int, len(a)+1)
	for i := range common {
		common[i] = make([]int, len(b)+1)
	}
	for i := len(a) - 1; i >= 0; i-- {
		for j := len(b) - 1; j >= 0; j-- {
			if a[i] == b[j] {
				common[i][j] = common[i+1][j+1] + 1
			} else {
				common[i][j] = max(common[i+1][j], common[i][j+1])
			}
		}
	}
	var out []string
	i, j := 0, 0
	for i < len(a) && j < len(b) {
		switch {
		case a[i] == b[j]:
			out = append(out, " "+a[i])
			i, j = i+1, j+1
		case common[i+1][j] >= common[i][j+1]:
			out = append(out, "-"+a[i])
			i++
		default:
			out = append(out, "+"+b[j])
			j++
		}
	}
	out = append(out, linesWith('-', a[i:])...)
	return append(out, linesWith('+', b[j:])...)
}
