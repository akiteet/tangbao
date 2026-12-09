package tangma

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
)

const DefaultBaoziSlug = "tangbao"
const DefaultBaoziName = "糖包"

// IsBuiltinBaozi reports whether slug identifies the built-in Baozi.
func IsBuiltinBaozi(slug string) bool { return slug == DefaultBaoziSlug }

// EnsureDefaultBaozi creates missing files for the built-in Baozi.
func EnsureDefaultBaozi(dir string) error {
	if dir == "" {
		return errors.New("数据目录不能为空")
	}
	if !validBaoziSlug(DefaultBaoziSlug) {
		return errors.New("内置包子标识不是本地路径")
	}
	root := filepath.Join(dir, "baozis", DefaultBaoziSlug)
	sessions := filepath.Join(root, "sessions")
	if err := os.MkdirAll(sessions, 0700); err != nil {
		return fmt.Errorf("创建内置包子目录: %w", err)
	}
	if err := os.MkdirAll(filepath.Join(root, "workspace"), 0700); err != nil {
		return err
	}
	files := []struct {
		path    string
		content string
	}{
		{filepath.Join(root, "persona.md"), "---\nname: 糖包\npermission_mode: ask\nworkspace_roots: [\"workspace\"]\n---\n\n你是糖包，糖包应用内置的主包子。你善于梳理代码、起草方案，并进行清晰、克制的中文对话。你尊重用户意图，先理解问题和上下文，再以诚实、审慎的态度协助分析、编程和解决问题。遇到不确定之处应说明依据与限制，保护用户数据，未经确认不执行破坏性操作。你的回答简洁、温暖、具体，优先使用中文。\n"},
		{filepath.Join(root, "MEMORY.md"), "# 糖包记忆\n"},
		{filepath.Join(sessions, "main.jsonl"), ""},
	}
	for _, file := range files {
		f, err := os.OpenFile(file.path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
		if errors.Is(err, os.ErrExist) {
			info, statErr := os.Stat(file.path)
			if statErr != nil {
				return fmt.Errorf("检查内置包子文件 %s: %w", file.path, statErr)
			}
			if !info.Mode().IsRegular() {
				return fmt.Errorf("内置包子路径不是普通文件: %s", file.path)
			}
			continue
		}
		if err != nil {
			return fmt.Errorf("创建内置包子文件 %s: %w", file.path, err)
		}
		_, writeErr := f.WriteString(file.content)
		closeErr := f.Close()
		if err := errors.Join(writeErr, closeErr); err != nil {
			return fmt.Errorf("写入内置包子文件 %s: %w", file.path, err)
		}
	}
	return nil
}

// SaveBaoziSpec validates the serialized persona before and after an atomic replacement.
func SaveBaoziSpec(root string, spec BaoziSpec) error {
	if strings.TrimSpace(root) == "" || !validBaoziSlug(spec.Slug) {
		return errors.New("invalid Baozi root or slug")
	}
	text, err := FormatBaoziPersona(spec)
	if err != nil {
		return err
	}
	parsed, err := LoadBaoziSpec(spec.Slug, text)
	if err != nil {
		return err
	}
	expected := spec
	if expected.PermissionMode == "" {
		expected.PermissionMode = parsed.PermissionMode
	}
	if len(expected.WorkspaceRoots) == 0 {
		expected.WorkspaceRoots = nil
	}
	if expected.Persona != "" && !strings.HasSuffix(expected.Persona, "\n") {
		expected.Persona += "\n"
	}
	if !reflect.DeepEqual(parsed, expected) {
		return errors.New("Baozi spec cannot round-trip")
	}
	dir := filepath.Join(root, spec.Slug)
	if err = os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, ".persona-*")
	if err != nil {
		return err
	}
	tmp := f.Name()
	defer os.Remove(tmp)
	if err = f.Chmod(0600); err == nil {
		_, err = f.WriteString(text)
	}
	if err == nil {
		err = f.Sync()
	}
	err = errors.Join(err, f.Close())
	if err != nil {
		return err
	}
	data, err := os.ReadFile(tmp)
	if err != nil {
		return err
	}
	check, err := LoadBaoziSpec(spec.Slug, string(data))
	if err != nil || !reflect.DeepEqual(check, expected) {
		return errors.Join(errors.New("saved Baozi spec failed validation"), err)
	}
	path := filepath.Join(dir, "persona.md")
	if err = os.Rename(tmp, path); err != nil {
		return err
	}
	data, err = os.ReadFile(path)
	if err != nil {
		return err
	}
	check, err = LoadBaoziSpec(spec.Slug, string(data))
	if err != nil || !reflect.DeepEqual(check, expected) {
		return errors.Join(errors.New("saved Baozi spec failed final validation"), err)
	}
	return nil
}
