package a3logo

import (
	"fmt"
	"image"
	"image/png"
	"os"
	"path/filepath"
)

// Asset is one generated PNG under docs/assets.
type Asset struct {
	// Name is the output PNG filename.
	Name string
	// Size is the square canvas size in pixels.
	Size int
	// Theme selects the mark variant rendered for the asset.
	Theme Theme
}

// Assets lists every PNG the mark ships as.
func Assets() []Asset {
	assets := []Asset{
		{Name: "a3-logo.png", Size: logoSize, Theme: ThemeDark},
		{Name: "a3-logo-dark.png", Size: logoSize, Theme: ThemeDark},
		{Name: "a3-logo-light.png", Size: logoSize, Theme: ThemeLight},
	}
	for _, size := range []int{32, 64, 128, 256, 512} {
		assets = append(assets, Asset{
			Name:  fmt.Sprintf("a3-icon-%d.png", size),
			Size:  size,
			Theme: ThemeDark,
		})
	}
	return assets
}

// WriteAssets renders every asset into dir, overwriting what is already there.
func WriteAssets(dir string) error {
	for _, asset := range Assets() {
		mark, err := Render(asset.Size, asset.Theme)
		if err != nil {
			return fmt.Errorf("render %s: %w", asset.Name, err)
		}
		path := filepath.Join(dir, asset.Name)
		if err := writePNG(path, mark); err != nil {
			return err
		}
	}
	return nil
}

func writePNG(path string, mark *image.RGBA) error {
	file, err := os.Create(path)
	if err != nil {
		return fmt.Errorf("create %s: %w", path, err)
	}
	encoder := png.Encoder{CompressionLevel: png.BestCompression}
	if err := encoder.Encode(file, mark); err != nil {
		file.Close()
		return fmt.Errorf("encode %s: %w", path, err)
	}
	if err := file.Close(); err != nil {
		return fmt.Errorf("close %s: %w", path, err)
	}
	return nil
}
