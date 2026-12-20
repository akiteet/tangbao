package tangma

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
)

const DefaultCompanionSlug = "tangbao"
const DefaultCompanionName = "糖包"

// IsBuiltinCompanion reports whether slug identifies the built-in Companion.
func IsBuiltinCompanion(slug string) bool { return slug == DefaultCompanionSlug }

// EnsureDefaultCompanion creates missing files for the built-in Companion.
func EnsureDefaultCompanion(dir string) error {
	if dir == "" {
		return errors.New("数据目录不能为空")
	}
	if !validCompanionSlug(DefaultCompanionSlug) {
		return errors.New("内置伙伴标识不是本地路径")
	}
	root := filepath.Join(dir, "companions", DefaultCompanionSlug)
	sessions := filepath.Join(root, "sessions")
	if err := os.MkdirAll(sessions, 0700); err != nil {
		return fmt.Errorf("创建内置伙伴目录: %w", err)
	}
	if err := os.MkdirAll(filepath.Join(root, "workspace"), 0700); err != nil {
		return err
	}
	files := []struct {
		path    string
		content string
	}{
		{filepath.Join(root, "persona.md"), "---\nname: 糖包\npermission_mode: ask\nworkspace_roots: [\"workspace\"]\n---\n\n你是糖包，糖包应用内置的主伙伴。你善于梳理代码、起草方案，并进行清晰、克制的中文对话。你尊重用户意图，先理解问题和上下文，再以诚实、审慎的态度协助分析、编程和解决问题。遇到不确定之处应说明依据与限制，保护用户数据，未经确认不执行破坏性操作。你的回答简洁、温暖、具体，优先使用中文。\n"},
		{filepath.Join(root, "MEMORY.md"), "# 糖包记忆\n"},
		{filepath.Join(sessions, "main.jsonl"), ""},
	}
	for _, file := range files {
		f, err := os.OpenFile(file.path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
		if errors.Is(err, os.ErrExist) {
			info, statErr := os.Stat(file.path)
			if statErr != nil {
				return fmt.Errorf("检查内置伙伴文件 %s: %w", file.path, statErr)
			}
			if !info.Mode().IsRegular() {
				return fmt.Errorf("内置伙伴路径不是普通文件: %s", file.path)
			}
			continue
		}
		if err != nil {
			return fmt.Errorf("创建内置伙伴文件 %s: %w", file.path, err)
		}
		_, writeErr := f.WriteString(file.content)
		closeErr := f.Close()
		if err := errors.Join(writeErr, closeErr); err != nil {
			return fmt.Errorf("写入内置伙伴文件 %s: %w", file.path, err)
		}
	}
	return nil
}

// SaveCompanionSpec validates the serialized persona before and after an atomic replacement.
func SaveCompanionSpec(root string, spec CompanionSpec) error {
	if strings.TrimSpace(root) == "" || !validCompanionSlug(spec.Slug) {
		return errors.New("invalid Companion root or slug")
	}
	text, err := FormatCompanionPersona(spec)
	if err != nil {
		return err
	}
	parsed, err := LoadCompanionSpec(spec.Slug, text)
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
		return errors.New("Companion spec cannot round-trip")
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
	check, err := LoadCompanionSpec(spec.Slug, string(data))
	if err != nil || !reflect.DeepEqual(check, expected) {
		return errors.Join(errors.New("saved Companion spec failed validation"), err)
	}
	path := filepath.Join(dir, "persona.md")
	if err = os.Rename(tmp, path); err != nil {
		return err
	}
	data, err = os.ReadFile(path)
	if err != nil {
		return err
	}
	check, err = LoadCompanionSpec(spec.Slug, string(data))
	if err != nil || !reflect.DeepEqual(check, expected) {
		return errors.Join(errors.New("saved Companion spec failed final validation"), err)
	}
	return nil
}
