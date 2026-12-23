package a3

import (
	"encoding/base64"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/grafana/a3/internal/providers"
)

func validateImages(req Request, native bool) error {
	if len(req.Images) == 0 {
		return nil
	}
	if !native || !takesImages(req.Provider) {
		return fmt.Errorf("provider %q does not take images through its protocol", req.Provider)
	}
	if req.Prompt == "" {
		return errors.New("images need a prompt")
	}
	for _, image := range req.Images {
		if !filepath.IsAbs(image.Path) {
			return fmt.Errorf("image %q needs an absolute path", image.Path)
		}
		subtype, ok := strings.CutPrefix(image.MediaType, "image/")
		if !ok || subtype == "" {
			return fmt.Errorf("image %q has media type %q, not image/*", image.Path, image.MediaType)
		}
	}
	return nil
}

// takesImages reports a provider whose protocol carries images: Pi takes
// them in its RPC prompt.
func takesImages(provider Provider) bool {
	return provider == Claude || provider == Codex || provider == CursorSDK || provider == Pi || usesACP(provider)
}

// inlineImages reads the images of a provider that takes them inline. Codex
// reads each file by its path, so it gets none.
func inlineImages(req Request) ([]providers.Image, error) {
	if len(req.Images) == 0 || req.Provider == Codex {
		return nil, nil
	}
	images := make([]providers.Image, 0, len(req.Images))
	for _, image := range req.Images {
		data, err := os.ReadFile(image.Path)
		if err != nil {
			return nil, fmt.Errorf("read image: %w", err)
		}
		images = append(images, providers.Image{MediaType: image.MediaType, Data: base64.StdEncoding.EncodeToString(data)})
	}
	return images, nil
}

func imagePaths(images []Image) []string {
	paths := make([]string, 0, len(images))
	for _, image := range images {
		paths = append(paths, image.Path)
	}
	return paths
}

func validateAttachments(req Request, native bool) error {
	if len(req.Attachments) == 0 {
		return nil
	}
	if !native || !usesACP(req.Provider) {
		return fmt.Errorf("provider %q does not take attachments through its protocol", req.Provider)
	}
	if req.Prompt == "" {
		return errors.New("attachments need a prompt")
	}
	for _, attachment := range req.Attachments {
		if !filepath.IsAbs(attachment.Path) {
			return fmt.Errorf("attachment %q needs an absolute path", attachment.Path)
		}
	}
	return nil
}

func providerAttachments(attachments []Attachment) []providers.Attachment {
	if len(attachments) == 0 {
		return nil
	}
	out := make([]providers.Attachment, len(attachments))
	for i, attachment := range attachments {
		out[i] = providers.Attachment{
			Path:      attachment.Path,
			Name:      attachment.Name,
			MediaType: attachment.MediaType,
			PathOnly:  attachment.PathOnly,
		}
	}
	return out
}
