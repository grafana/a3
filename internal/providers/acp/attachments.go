package acp

import (
	"bytes"
	"encoding/base64"
	"encoding/binary"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"unicode/utf16"
	"unicode/utf8"

	acpsdk "github.com/coder/acp-go-sdk"
	"github.com/grafana/a3/internal/providers"
)

const (
	maxAudioAttachmentBytes = 20 << 20
	maxTextAttachmentBytes  = 1 << 20
	maxTotalAttachmentBytes = 50 << 20
)

var acpAudioMimeTypes = map[string]bool{
	"audio/aac":   true,
	"audio/flac":  true,
	"audio/mp3":   true,
	"audio/mpeg":  true,
	"audio/mp4":   true,
	"audio/m4a":   true,
	"audio/x-m4a": true,
	"audio/ogg":   true,
	"audio/opus":  true,
	"audio/wav":   true,
	"audio/x-wav": true,
	"audio/webm":  true,
}

var acpTextMimeTypes = map[string]bool{
	"application/json":       true,
	"application/ld+json":    true,
	"application/javascript": true,
	"application/typescript": true,
	"application/xml":        true,
	"application/yaml":       true,
	"application/x-yaml":     true,
	"application/x-sh":       true,
}

var acpTextExtensions = map[string]bool{
	".txt": true, ".md": true, ".mdx": true, ".json": true, ".jsonl": true,
	".yaml": true, ".yml": true, ".toml": true, ".xml": true, ".csv": true, ".tsv": true,
	".js": true, ".jsx": true, ".mjs": true, ".cjs": true, ".ts": true, ".tsx": true,
	".html": true, ".css": true, ".scss": true, ".less": true,
	".py": true, ".rs": true, ".go": true, ".java": true, ".kt": true, ".swift": true,
	".c": true, ".h": true, ".cc": true, ".cpp": true, ".hpp": true, ".cs": true,
	".rb": true, ".php": true, ".sh": true, ".bash": true, ".zsh": true,
	".sql": true, ".graphql": true, ".svelte": true, ".vue": true,
	".log": true, ".diff": true, ".patch": true, ".ini": true, ".conf": true,
}

// attachmentBlocks turns saved non-image files into native ACP content blocks
// within the agent's advertised promptCapabilities and shared size budget.
// Files outside those rules remain path-only in the prompt text.
func attachmentBlocks(attachments []providers.Attachment, caps acpsdk.PromptCapabilities, initialBytes int) []acpsdk.ContentBlock {
	var blocks []acpsdk.ContentBlock
	totalBytes := initialBytes
	for _, att := range attachments {
		if att.Path == "" {
			continue
		}
		block, size, ok := inlineAttachment(att, caps, totalBytes)
		if !ok {
			name := att.Name
			if name == "" {
				name = filepath.Base(att.Path)
			}
			block = acpsdk.TextBlock(fmt.Sprintf("Attachment %q (%s), available at %s", name, att.MediaType, att.Path))
		}
		blocks = append(blocks, block)
		totalBytes += size
	}
	return blocks
}

func inlineAttachment(att providers.Attachment, caps acpsdk.PromptCapabilities, totalBytes int) (acpsdk.ContentBlock, int, bool) {
	if att.PathOnly {
		return acpsdk.ContentBlock{}, 0, false
	}
	mimeType := strings.ToLower(strings.TrimSpace(strings.Split(att.MediaType, ";")[0]))
	name := att.Name
	if name == "" {
		name = filepath.Base(att.Path)
	}
	isAudio := acpAudioMimeTypes[mimeType]
	isPDF := mimeType == "application/pdf"
	isText := !isAudio && !isPDF && (strings.HasPrefix(mimeType, "text/") || acpTextMimeTypes[mimeType] || acpTextExtensions[strings.ToLower(filepath.Ext(name))])
	if isAudio && !caps.Audio || (isPDF || isText) && !caps.EmbeddedContext || !isAudio && !isPDF && !isText {
		return acpsdk.ContentBlock{}, 0, false
	}
	info, err := os.Stat(att.Path)
	if err != nil || !info.Mode().IsRegular() || info.Size() <= 0 {
		return acpsdk.ContentBlock{}, 0, false
	}
	limit := int64(maxTextAttachmentBytes)
	if isAudio {
		limit = maxAudioAttachmentBytes
	}
	if isPDF {
		limit = maxTotalAttachmentBytes
	}
	if info.Size() > limit || int64(totalBytes)+info.Size() > maxTotalAttachmentBytes {
		return acpsdk.ContentBlock{}, 0, false
	}
	uri := fileURL(att.Path)
	if isPDF {
		size := info.Size()
		block := acpsdk.ResourceLinkBlock(name, uri)
		block.ResourceLink.MimeType = &mimeType
		block.ResourceLink.Size = &size
		return block, int(size), true
	}
	data, ok := readBoundedFile(att.Path, limit)
	if !ok || totalBytes+len(data) > maxTotalAttachmentBytes {
		return acpsdk.ContentBlock{}, 0, false
	}
	if isAudio {
		return acpsdk.AudioBlock(base64.StdEncoding.EncodeToString(data), mimeType), len(data), true
	}
	text, ok := decodePromptText(data)
	if !ok {
		return acpsdk.ContentBlock{}, 0, false
	}
	if mimeType == "" {
		mimeType = "text/plain"
	}
	return acpsdk.ResourceBlock(acpsdk.EmbeddedResourceResource{TextResourceContents: &acpsdk.TextResourceContents{Uri: uri, MimeType: &mimeType, Text: text}}), len(data), true
}

func readBoundedFile(path string, limit int64) ([]byte, bool) {
	f, err := os.Open(path) //nolint:gosec // Path is an absolute attachment path validated by the caller.
	if err != nil {
		return nil, false
	}
	defer func() { _ = f.Close() }()
	data, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil || int64(len(data)) > limit || len(data) == 0 {
		return nil, false
	}
	return data, true
}

func decodePromptText(data []byte) (string, bool) {
	if len(data) >= 2 && data[0] == 0xff && data[1] == 0xfe {
		return decodeUTF16(data[2:], binary.LittleEndian)
	}
	if len(data) >= 2 && data[0] == 0xfe && data[1] == 0xff {
		return decodeUTF16(data[2:], binary.BigEndian)
	}
	if bytes.IndexByte(data, 0) >= 0 || !utf8.Valid(data) {
		return "", false
	}
	return string(data), true
}

func decodeUTF16(data []byte, order binary.ByteOrder) (string, bool) {
	if len(data)%2 != 0 {
		return "", false
	}
	units := make([]uint16, len(data)/2)
	for i := range units {
		units[i] = order.Uint16(data[i*2:])
		if units[i] == 0 {
			return "", false
		}
	}
	return string(utf16.Decode(units)), true
}

func fileURL(path string) string {
	slashed := filepath.ToSlash(path)
	if !strings.HasPrefix(slashed, "/") {
		slashed = "/" + slashed
	}
	return (&url.URL{Scheme: "file", Path: slashed}).String()
}
