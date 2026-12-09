package sessionlog

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"tangbao/agent"
)

var legacyImageExtensions = map[string]string{
	"image/png": ".png", "image/jpeg": ".jpg", "image/gif": ".gif", "image/webp": ".webp",
	"image/bmp": ".bmp", "image/svg+xml": ".svg", "image/avif": ".avif",
}

func legacyImagesDir(journal string) string {
	return filepath.Join(filepath.Dir(journal), ".images")
}

func storeLegacyImages(journal string, images []string) ([]agent.Attachment, error) {
	dir := legacyImagesDir(journal)
	if err := os.MkdirAll(dir, 0700); err != nil {
		return nil, err
	}
	refs := make([]agent.Attachment, 0, len(images))
	for _, image := range images {
		header, payload, ok := strings.Cut(image, ",")
		mime, valid := strings.CutSuffix(strings.TrimPrefix(header, "data:"), ";base64")
		ext := legacyImageExtensions[mime]
		if !ok || !valid || ext == "" || payload == "" {
			return nil, fmt.Errorf("invalid session image data URL")
		}
		data, err := base64.StdEncoding.DecodeString(payload)
		if err != nil {
			return nil, fmt.Errorf("invalid session image encoding: %w", err)
		}
		hash := fmt.Sprintf("%x", sha256.Sum256(data))
		path := filepath.Join(dir, hash+ext)
		if err := writeImageFile(path, data); err != nil {
			return nil, err
		}
		refs = append(refs, agent.Attachment{Path: path, SHA256: hash})
	}
	return refs, nil
}

func writeImageFile(path string, data []byte) error {
	if _, err := os.Stat(path); err == nil {
		return nil
	}
	f, err := os.CreateTemp(filepath.Dir(path), ".image-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	_, writeErr := f.Write(data)
	closeErr := f.Close()
	if writeErr != nil {
		return writeErr
	}
	if closeErr != nil {
		return closeErr
	}
	if err := os.Rename(f.Name(), path); err != nil {
		if _, existsErr := os.Stat(path); existsErr != nil {
			return err
		}
	}
	return nil
}

// LegacyImages restores the data URLs expected by the existing WebView bindings
// from private image blobs. Arbitrary local composer attachments are excluded.
func LegacyImages(journal string, msg agent.Message) []string {
	if len(msg.Images) != 0 {
		return msg.Images
	}
	dir := legacyImagesDir(journal)
	var images []string
	for _, ref := range msg.Attachments {
		ext := filepath.Ext(ref.Path)
		if hash, err := hex.DecodeString(ref.SHA256); err != nil || len(hash) != sha256.Size || filepath.Join(dir, ref.SHA256+ext) != ref.Path {
			continue
		}
		for mime, knownExt := range legacyImageExtensions {
			if ext != knownExt {
				continue
			}
			data, err := os.ReadFile(ref.Path)
			if err == nil && fmt.Sprintf("%x", sha256.Sum256(data)) == ref.SHA256 {
				images = append(images, "data:"+mime+";base64,"+base64.StdEncoding.EncodeToString(data))
			}
			break
		}
	}
	return images
}
