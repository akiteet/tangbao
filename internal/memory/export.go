package memory

import (
	"archive/zip"
	"errors"
	"fmt"
	"io"
	"path/filepath"
)

// ExportZIP streams the recognized text files using paths relative to the
// memory root. An empty companion exports USER.md and every Companion.
func (e *Engine) ExportZIP(w io.Writer, companion string) (result error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if companion != "" {
		if !validSlug(companion) {
			return fmt.Errorf("invalid Companion slug %q", companion)
		}
		dir := filepath.Join("companions", companion)
		if _, err := e.confinedPath(dir); err != nil {
			return err
		}
		info, err := e.root.Stat(dir)
		if err != nil {
			return err
		}
		if !info.IsDir() {
			return fmt.Errorf("Companion %q is not a directory", companion)
		}
	}
	paths, err := e.memoryFiles(companion, true)
	if err != nil {
		return err
	}
	archive := zip.NewWriter(w)
	defer func() { result = errors.Join(result, archive.Close()) }()
	for _, name := range paths {
		if err := e.exportFile(archive, name); err != nil {
			return err
		}
	}
	return nil
}

func (e *Engine) exportFile(archive *zip.Writer, name string) (result error) {
	if _, err := e.confinedPath(name); err != nil {
		return err
	}
	f, err := e.root.Open(name)
	if err != nil {
		return err
	}
	defer func() { result = errors.Join(result, f.Close()) }()
	entry, err := archive.Create(filepath.ToSlash(name))
	if err != nil {
		return err
	}
	_, err = io.Copy(entry, f)
	return err
}
