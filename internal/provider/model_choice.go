package provider

import (
	"fmt"
	"strings"
)

const (
	DefaultModelSetting       = "native.defaultModel"
	DefaultImageModelSetting  = "native.defaultImageModel"
	DefaultVisionModelSetting = "native.defaultVisionModel"
)

// DefaultModelProvider returns the account that owns a saved selection.
// Both the current NUL-separated and legacy slash-separated keys are accepted.
func DefaultModelProvider(value string) string {
	value = strings.TrimSpace(value)
	id, _, ok := strings.Cut(value, "\x00")
	if !ok {
		id, _, ok = strings.Cut(value, "/")
	}
	if !ok {
		return ""
	}
	return strings.TrimSpace(id)
}

// ResolveModel validates explicit overrides. When no explicit override is
// given, an empty or obsolete global default cleanly resolves to the first valid
// configured provider and model in the user's order.
func ResolveModel(list []ProviderInfo, preferred, id, model string) (string, string, error) {
	id = strings.TrimSpace(id)
	model = strings.TrimSpace(model)
	choose := func(id, model string) (string, string, bool) {
		for _, p := range list {
			if !p.Enabled || !p.Configured || (id != "" && p.ID != id) {
				continue
			}
			if model == "" {
				if len(p.Models) == 0 {
					if m := strings.TrimSpace(p.Model); m != "" {
						return p.ID, m, true
					}
					continue
				}
				if p.Model != "" {
					for _, m := range p.Models {
						if m.ID == p.Model {
							return p.ID, m.ID, true
						}
					}
				}
				for _, m := range p.Models {
					if m.ID != "" {
						return p.ID, m.ID, true
					}
				}
				continue
			}
			if len(p.Models) == 0 {
				if model == p.Model {
					return p.ID, model, true
				}
				continue
			}
			for _, m := range p.Models {
				if m.ID == model {
					return p.ID, m.ID, true
				}
			}
		}
		return "", "", false
	}
	if id != "" || model != "" {
		if pid, m, ok := choose(id, model); ok {
			return pid, m, nil
		}
		if model == "" {
			return "", "", fmt.Errorf("所选供应商 %q 不可用或未配置模型，请重新选择模型", id)
		}
		return "", "", fmt.Errorf("所选模型 %q 已移除或供应商不可用，请重新选择模型", model)
	}
	preferred = strings.TrimSpace(preferred)
	if pid, m, ok := strings.Cut(preferred, "\x00"); ok {
		if strings.TrimSpace(pid) != "" && strings.TrimSpace(m) != "" {
			if p, v, found := choose(strings.TrimSpace(pid), strings.TrimSpace(m)); found {
				return p, v, nil
			}
		}
	} else if pid, m, ok := strings.Cut(preferred, "/"); ok {
		if strings.TrimSpace(pid) != "" && strings.TrimSpace(m) != "" {
			if p, v, found := choose(strings.TrimSpace(pid), strings.TrimSpace(m)); found {
				return p, v, nil
			}
		}
	}
	if p, v, ok := choose("", ""); ok {
		return p, v, nil
	}
	return "", "", fmt.Errorf("尚未配置可用模型，请前往模型设置")
}

// ResolveVisionModel resolves the explicitly configured Vision Model setting.
// Unlike ResolveModel, it never falls back to another model: it returns ok=true
// only when setting is non-empty and matches an enabled, configured provider
// whose model explicitly advertises image support (Images != nil && *Images).
func ResolveVisionModel(list []ProviderInfo, setting string) (string, string, bool) {
	setting = strings.TrimSpace(setting)
	if setting == "" {
		return "", "", false
	}
	pid, mid, ok := strings.Cut(setting, "\x00")
	if !ok {
		pid, mid, ok = strings.Cut(setting, "/")
	}
	if !ok {
		return "", "", false
	}
	pid = strings.TrimSpace(pid)
	mid = strings.TrimSpace(mid)
	if pid == "" || mid == "" {
		return "", "", false
	}
	for _, p := range list {
		if !p.Enabled || !p.Configured || p.ID != pid {
			continue
		}
		for _, m := range p.Models {
			if m.ID == mid && m.Images != nil && *m.Images {
				return p.ID, m.ID, true
			}
		}
		return "", "", false
	}
	return "", "", false
}
