package acp

import (
	"encoding/base64"
	"os"
	"path/filepath"
	"strings"
	"testing"

	acpsdk "github.com/coder/acp-go-sdk"
	"github.com/grafana/a3/internal/providers"
)

func TestAttachmentBlocksRespectCapabilitiesAndTypes(t *testing.T) {
	dir := t.TempDir()
	audioPath := filepath.Join(dir, "clip.mp3")
	opusPath := filepath.Join(dir, "voice.opus")
	pdfPath := filepath.Join(dir, "spec.pdf")
	textPath := filepath.Join(dir, "notes.md")
	pastedPath := filepath.Join(dir, "pasted-text.txt")
	videoPath := filepath.Join(dir, "demo.mp4")
	binaryTextPath := filepath.Join(dir, "fake.txt")

	for path, body := range map[string][]byte{
		audioPath:      []byte("ID3audio"),
		opusPath:       []byte("OggSopus"),
		pdfPath:        []byte("%PDF-1.7"),
		textPath:       []byte("# Heading\nhello"),
		pastedPath:     []byte("folded paste"),
		videoPath:      []byte("\x00\x00\x00\x18ftypmp42"),
		binaryTextPath: []byte("abc\x00def"),
	} {
		if err := os.WriteFile(path, body, 0o600); err != nil {
			t.Fatal(err)
		}
	}

	attachments := []providers.Attachment{
		{Path: audioPath, Name: "clip.mp3", MediaType: "audio/mpeg"},
		{Path: opusPath, Name: "voice.opus", MediaType: "audio/opus"},
		{Path: pdfPath, Name: "spec.pdf", MediaType: "application/pdf"},
		{Path: textPath, Name: "notes.md", MediaType: "text/markdown"},
		{Path: pastedPath, Name: "pasted-text.txt", MediaType: "text/plain", PathOnly: true},
		{Path: videoPath, Name: "demo.mp4", MediaType: "video/mp4"},
		{Path: binaryTextPath, Name: "fake.txt", MediaType: "text/plain"},
	}

	allCaps := acpsdk.PromptCapabilities{Audio: true, EmbeddedContext: true, Image: true}
	blocks := attachmentBlocks(attachments, allCaps, 0)
	if len(blocks) != 7 {
		t.Fatalf("got %d blocks, want 7 including explicit path fallbacks", len(blocks))
	}
	if blocks[0].Audio == nil || blocks[0].Audio.MimeType != "audio/mpeg" || blocks[0].Audio.Data != base64.StdEncoding.EncodeToString([]byte("ID3audio")) {
		t.Fatalf("unexpected audio block: %+v", blocks[0].Audio)
	}
	if blocks[1].Audio == nil || blocks[1].Audio.MimeType != "audio/opus" || blocks[1].Audio.Data != base64.StdEncoding.EncodeToString([]byte("OggSopus")) {
		t.Fatalf("unexpected opus audio block: %+v", blocks[1].Audio)
	}
	if blocks[2].ResourceLink == nil || blocks[2].ResourceLink.Name != "spec.pdf" || blocks[2].ResourceLink.MimeType == nil || *blocks[2].ResourceLink.MimeType != "application/pdf" {
		t.Fatalf("unexpected pdf block: %+v", blocks[2].ResourceLink)
	}
	if blocks[3].Resource == nil || blocks[3].Resource.Resource.TextResourceContents == nil || blocks[3].Resource.Resource.TextResourceContents.Text != "# Heading\nhello" {
		t.Fatalf("unexpected text block: %+v", blocks[3].Resource)
	}

	noCaps := attachmentBlocks(attachments, acpsdk.PromptCapabilities{}, 0)
	if len(noCaps) != len(attachments) {
		t.Fatalf("got %d blocks with no capabilities, want a path for every attachment", len(noCaps))
	}
}

func TestUnsupportedAndPathOnlyAttachmentsRemainVisible(t *testing.T) {
	attachments := []providers.Attachment{{Path: "/tmp/clip.mp4", Name: "clip.mp4", MediaType: "video/mp4"}, {Path: "/tmp/paste.txt", PathOnly: true, MediaType: "text/plain"}}
	blocks := attachmentBlocks(attachments, acpsdk.PromptCapabilities{}, 0)
	if len(blocks) != 2 {
		t.Fatalf("got %d blocks, want both file paths", len(blocks))
	}
	for i, block := range blocks {
		if block.Text == nil || !strings.Contains(block.Text.Text, attachments[i].Path) {
			t.Fatalf("attachment path missing from block %d: %+v", i, block)
		}
	}
}
