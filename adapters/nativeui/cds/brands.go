package cds

import (
	"sort"
	"strings"
	"sync"

	"github.com/egoist/mygo/ui"
	ailogo "github.com/yldm-tech/ai-logo/mygo"
)

type brandCacheEntry struct {
	svg     *ui.SVG
	isColor bool
}

type customBrandDef struct {
	svgXML  string
	isColor bool
}

var brandIconCache sync.Map // map[string]brandCacheEntry

var (
	ailogoCatalogOnce sync.Once
	ailogoIDList      []string
	ailogoIDSet       map[string]bool
	allIconsOnce      sync.Once
	allSelectableList []SelectableIcon
)

// SelectableIcon describes one icon option available in the engine icon picker.
type SelectableIcon struct {
	ID       string // stored value (e.g. "openai", "qoder", "cds:terminal")
	Label    string // display name
	Category string // "ai" | "cds"
}

func ensureAILogoCatalog() {
	ailogoCatalogOnce.Do(func() {
		ids, err := ailogo.IDs()
		if err != nil {
			ailogoIDSet = map[string]bool{}
			return
		}
		set := make(map[string]bool, len(ids))
		for _, id := range ids {
			set[id] = true
		}
		ailogoIDList = ids
		ailogoIDSet = set
	})
}

// AllSelectableIcons returns the cached list of all bundled brand logos
// (custom emblems + ai-logo catalog) and CDS vector icons for searchable pickers.
func AllSelectableIcons() []SelectableIcon {
	allIconsOnce.Do(func() {
		ensureAILogoCatalog()
		seen := make(map[string]bool, len(ailogoIDList)+len(customBrandSVGs)+64)
		var out []SelectableIcon

		// Popular AI / coding agent icons first so the initial picker view is immediately useful.
		featured := []string{
			"claudecode", "claude", "codex", "openai", "antigravity", "gemini",
			"qoder", "kimi", "opencode", "githubcopilot", "copilot", "omp", "pi", "codebuddy",
			"deepseek", "qwen", "zhipu", "minimax", "doubao", "hunyuan", "stepfun", "yi", "baichuan",
			"grok", "mistral", "meta", "cohere", "ollama", "openrouter", "cursor", "cline", "windsurf",
			"goose", "kilocode", "amp", "perplexity", "huggingface", "groq", "bedrock", "aws", "google",
			"anthropic", "nvidia", "vercel", "azure", "vertexai", "tangbao",
		}
		addBrand := func(id string) {
			if id == "" || seen[id] {
				return
			}
			seen[id] = true
			out = append(out, SelectableIcon{
				ID:       id,
				Label:    id,
				Category: "ai",
			})
		}
		for _, id := range featured {
			if id == "tangbao" || customBrandSVGs[id].svgXML != "" || ailogoIDSet[id] {
				addBrand(id)
			}
		}

		// Remaining custom brands + full ai-logo catalog sorted alphabetically.
		var rest []string
		for id := range customBrandSVGs {
			if !seen[id] {
				rest = append(rest, id)
			}
		}
		for _, id := range ailogoIDList {
			if !seen[id] {
				rest = append(rest, id)
			}
		}
		sort.Strings(rest)
		for _, id := range rest {
			addBrand(id)
		}

		// Embedded CDS vector icons (prefixed with "cds:" to avoid colliding with brand slugs like "spark").
		for _, name := range IconNames() {
			id := "cds:" + name
			if seen[id] {
				continue
			}
			seen[id] = true
			out = append(out, SelectableIcon{
				ID:       id,
				Label:    name,
				Category: "cds",
			})
		}
		allSelectableList = out
	})
	return allSelectableList
}

// customBrandSVGs provides crisp, theme-safe inline vector emblems for engines and
// providers that are absent from ai-logo or whose upstream color SVG relies on
// white-on-transparent paths / currentColor that vanish on light or dark surfaces.
var customBrandSVGs = map[string]customBrandDef{
	// Oh My Pi (omp): dark rounded square with crisp light-lavender geometric π mark.
	"omp": {
		isColor: true,
		svgXML:  `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24" width="24" height="24"><rect x="1" y="1" width="22" height="22" rx="5" fill="#111116"/><rect x="1.5" y="1.5" width="21" height="21" rx="4.5" fill="none" stroke="#2E2E3A" stroke-width="1"/><path d="M6 8.8c0-.7.6-1.3 1.3-1.3h10.4v2.1h-2.3v7.9h-2.3V9.6H10.2v7.9H7.9V9.6H6.9c-.4 0-.7.3-.9.6V8.8z" fill="#D8E0FF"/></svg>`,
	},
	// Pi (pi): stepped 3-color pixel Pi emblem matching the Pi CLI mark.
	"pi": {
		isColor: true,
		svgXML:  `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24" width="24" height="24"><path fill-rule="evenodd" clip-rule="evenodd" d="M1 1h16.5v11H12v5.5H6.5V23H1V1zm5.5 5.5V12H12V6.5H6.5z" fill="#2563EB"/><path d="M1 1h16.5v5.5H1V1z" fill="#F59E0B"/><path d="M17.5 12H23v11h-5.5V12z" fill="#EF4444"/></svg>`,
	},
	// Kimi Code (kimi): dark squircle badge so the white K and #1783FF dot stay sharp on light & dark themes.
	"kimi": {
		isColor: true,
		svgXML:  `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24" width="24" height="24"><rect x="1" y="1" width="22" height="22" rx="5" fill="#0B0F19"/><path d="M19.8 3.6a1.5 1.5 0 110 3h-1.3a.2.2 0 01-.2-.2V5.1a1.5 1.5 0 011.5-1.5z" fill="#1783FF"/><path d="M11.3 12.1l5.6-5.6c.1-.1.05-.32-.1-.32h-3a.15.15 0 00-.1.04l-6 6c-.1.1-.24.01-.24-.14V6.4c0-.1-.06-.18-.14-.18H5.2c-.08 0-.14.08-.14.18v12.4c0 .1.06.18.14.18h2.12c.08 0 .14-.08.14-.18v-2.5c0-.06.02-.1.05-.14l1.88-1.87a.12.12 0 01.16-.02l5.04 3.71a6 6 0 002.68 1c.09.01.16-.07.16-.18v-2.38c0-.09-.06-.16-.13-.18a3.9 3.9 0 01-1.57-.62l-4.36-3.16c-.1-.06-.1-.22-.02-.3z" fill="#FFFFFF"/></svg>`,
	},
	// Qoder / QoderCN (qoder): crisp two-tone emerald cube-Q mark without currentColor dependency.
	"qoder": {
		isColor: true,
		svgXML:  `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24" width="24" height="24"><path d="M11.6 1.2L20 5.6c1.5.8 2.4 2.4 2.4 4.4v6.7a1.5 1.5 0 01-2.1 1.4l-1.9-.8a7 7 0 01-3.3 1.4c-1.1.2-2.2 0-3.2-.5L3.6 13.8C2.1 13 1.2 11.4 1.2 9.4V7.8c0-2.6 1.5-5 4-6.2C7.3.6 9.6.5 11.6 1.2z" fill="#16A34A"/><path d="M22.4 13.8v-3.7c0-2-.9-3.6-2.4-4.4l-8.1-4.3c1.5.8 2.4 2.4 2.4 4.4v3.7a6.6 6.6 0 01-4.5 6.3 6.2 6.2 0 01-3.7.2l7.8 4.1c1.1.5 2.4.6 3.7.2a6.6 6.6 0 002-.9l1.8.8c.5.2 1-.1 1-.7v-5.7z" fill="#2ADB5C"/><ellipse cx="9.8" cy="10.2" rx="3.4" ry="4.1" fill="#0F172A" opacity="0.22"/></svg>`,
	},
	// PowerShell 7 (pwsh): modern dark charcoal parallelogram emblem (matches Windows Terminal).
	"shell-pwsh": {
		isColor: true,
		svgXML:  `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24" width="24" height="24"><path d="M5.4 3.5h15.2c1.1 0 1.8.9 1.6 2l-2.6 13c-.2 1-1.1 2-2.2 2H3.4c-1.1 0-1.8-.9-1.6-2l2.6-13c.2-1 1.1-2 2-2z" fill="#181E29"/><path d="M5.4 3.5h15.2c1.1 0 1.8.9 1.6 2l-2.6 13c-.2 1-1.1 2-2.2 2H3.4c-1.1 0-1.8-.9-1.6-2l2.6-13c.2-1 1.1-2 2-2z" fill="none" stroke="#60A5FA" stroke-width="1.3"/><path d="M7.6 8.2L13.1 12l-6.3 3.9" fill="none" stroke="#60A5FA" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"/><line x1="12.2" y1="16.2" x2="16.6" y2="16.2" stroke="#FFFFFF" stroke-width="2" stroke-linecap="round"/></svg>`,
	},
	// Windows PowerShell 5.1: classic deep Windows blue parallelogram emblem.
	"shell-powershell": {
		isColor: true,
		svgXML:  `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24" width="24" height="24"><path d="M5.4 3.5h15.2c1.1 0 1.8.9 1.6 2l-2.6 13c-.2 1-1.1 2-2.2 2H3.4c-1.1 0-1.8-.9-1.6-2l2.6-13c.2-1 1.1-2 2-2z" fill="#012456"/><path d="M5.4 3.5h15.2c1.1 0 1.8.9 1.6 2l-2.6 13c-.2 1-1.1 2-2.2 2H3.4c-1.1 0-1.8-.9-1.6-2l2.6-13c.2-1 1.1-2 2-2z" fill="none" stroke="#3B82F6" stroke-width="1.3"/><path d="M7.6 8.2L13.1 12l-6.3 3.9" fill="none" stroke="#FFFFFF" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"/><line x1="12.2" y1="16.2" x2="16.6" y2="16.2" stroke="#93C5FD" stroke-width="2" stroke-linecap="round"/></svg>`,
	},
	// Windows Command Prompt classic window emblem with C:\_.
	"shell-cmd": {
		isColor: true,
		svgXML:  `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24" width="24" height="24"><rect x="1.5" y="3" width="21" height="18" rx="2.5" fill="#18181B" stroke="#52525B" stroke-width="1.2"/><path d="M2 5.5A2 2 0 014 3.5h16a2 2 0 012 2V7.5H2V5.5z" fill="#E4E4E7"/><circle cx="18.8" cy="5.5" r="0.9" fill="#EF4444"/><path d="M9.6 11.4a2.4 2.4 0 100 4.2" fill="none" stroke="#FFFFFF" stroke-width="1.8" stroke-linecap="round"/><line x1="12.4" y1="10.8" x2="14.4" y2="16" stroke="#A1A1AA" stroke-width="1.5" stroke-linecap="round"/><line x1="15.8" y1="15.8" x2="19.2" y2="15.8" stroke="#FFFFFF" stroke-width="1.8" stroke-linecap="round"/></svg>`,
	},
	// Git Bash official orange Git diamond logo.
	"shell-git-bash": {
		isColor: true,
		svgXML:  `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24" width="24" height="24"><rect x="4.2" y="4.2" width="15.6" height="15.6" rx="2.6" transform="rotate(45 12 12)" fill="#F05032"/><circle cx="9.6" cy="9.4" r="1.6" fill="#FFFFFF"/><circle cx="15.2" cy="12" r="1.6" fill="#FFFFFF"/><circle cx="9.6" cy="15.4" r="1.6" fill="#FFFFFF"/><path d="M7.2 7l2.4 2.4m0 0v6m0-6l5.6 2.6" stroke="#FFFFFF" stroke-width="1.7" stroke-linecap="round"/></svg>`,
	},
	// GNU Bash / POSIX shell emblem (distinct from Git Bash diamond).
	"shell-bash": {
		isColor: true,
		svgXML:  `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24" width="24" height="24"><rect x="2" y="2.5" width="20" height="19" rx="4" fill="#1F2937" stroke="#374151" stroke-width="1.2"/><path d="M10.4 7.8c-.3-.2-.8-.4-1.4-.4-1 0-1.6.5-1.6 1.2 0 .8.6 1.1 1.6 1.4 1.2.4 2 .9 2 2.1 0 1.2-.9 2-2.2 2.1v1.1M8.8 6.4v1M10.7 13.4c-.4.4-1.1.7-1.9.7-.9 0-1.5-.3-1.8-.6" fill="none" stroke="#4ADE80" stroke-width="1.6" stroke-linecap="round" stroke-linejoin="round"/><line x1="13" y1="15.2" x2="17.8" y2="15.2" stroke="#F8FAFC" stroke-width="1.9" stroke-linecap="round"/></svg>`,
	},
	// Zsh shell emblem.
	"shell-zsh": {
		isColor: true,
		svgXML:  `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24" width="24" height="24"><rect x="2" y="2.5" width="20" height="19" rx="4" fill="#0F172A" stroke="#334155" stroke-width="1.2"/><path d="M6.5 9h5.2l-5.2 6h5.2" fill="none" stroke="#38BDF8" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round"/><line x1="17.8" y1="9" x2="13.8" y2="15" stroke="#E2E8F0" stroke-width="1.6" stroke-linecap="round"/><circle cx="14.2" cy="9.7" r="1.1" fill="#38BDF8"/><circle cx="17.4" cy="14.3" r="1.1" fill="#E2E8F0"/></svg>`,
	},
	// Fish shell emblem.
	"shell-fish": {
		isColor: true,
		svgXML:  `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24" width="24" height="24"><rect x="2" y="2.5" width="20" height="19" rx="4" fill="#0F2D2E" stroke="#1F5152" stroke-width="1.2"/><path d="M4.8 12c2.2-3.4 5.4-4.7 8.8-3.8 1.5.4 2.7 1.2 3.8 2.2l2.1-1.9v7l-2.1-1.9c-1.1 1-2.3 1.8-3.8 2.2-3.4.9-6.6-.4-8.8-3.8z" fill="#2DD4BF"/><circle cx="9.1" cy="11.2" r="1.1" fill="#0F2D2E"/><path d="M12.5 8.8c-1 2.2-1 4.2 0 6.4" fill="none" stroke="#0F2D2E" stroke-width="1.2" stroke-linecap="round"/></svg>`,
	},
	// Nushell emblem.
	"shell-nu": {
		isColor: true,
		svgXML:  `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24" width="24" height="24"><rect x="2" y="2.5" width="20" height="19" rx="4" fill="#0D1F14" stroke="#166534" stroke-width="1.2"/><path d="M7.2 8.2L12 12l-4.8 3.8" fill="none" stroke="#4ADE80" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"/><path d="M12.2 8.2L17 12l-4.8 3.8" fill="none" stroke="#86EFAC" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"/></svg>`,
	},
	// MSYS2 emblem.
	"shell-msys2": {
		isColor: true,
		svgXML:  `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24" width="24" height="24"><rect x="2" y="2.5" width="20" height="19" rx="4" fill="#2E1065" stroke="#6D28D9" stroke-width="1.2"/><path d="M6.2 15.8V8.4l3.3 4.2 3.3-4.2v7.4" fill="none" stroke="#DDD6FE" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round"/><path d="M15.2 9.6c0-.8.7-1.3 1.5-1.3s1.5.5 1.5 1.3c0 .9-.7 1.4-1.5 2l-1.6 1.2v2.9h3.2" fill="none" stroke="#C084FC" stroke-width="1.5" stroke-linecap="round" stroke-linejoin="round"/></svg>`,
	},
	// Cygwin emblem.
	"shell-cygwin": {
		isColor: true,
		svgXML:  `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24" width="24" height="24"><rect x="2" y="2.5" width="20" height="19" rx="4" fill="#083344" stroke="#0891B2" stroke-width="1.2"/><path d="M16.2 8.3a5.2 5.2 0 1 0 0 7.4" fill="none" stroke="#22D3EE" stroke-width="2.1" stroke-linecap="round"/><polyline points="11.5 9.8 14.2 12 11.5 14.2" fill="none" stroke="#E0F2FE" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round"/></svg>`,
	},
	// WSL Linux Tux penguin emblem.
	"shell-wsl": {
		isColor: true,
		svgXML:  `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24" width="24" height="24"><path d="M12 2.2c-3.4 0-5.4 2.5-5.4 6 0 2.1-1.8 4.4-2.1 7.2-.3 2.7 1.6 5.2 4.3 5.4h6.4c2.7-.2 4.6-2.7 4.3-5.4-.3-2.8-2.1-5.1-2.1-7.2 0-3.5-2-6-5.4-6z" fill="#1E293B"/><ellipse cx="12" cy="14.6" rx="4.4" ry="5.1" fill="#F8FAFC"/><circle cx="10" cy="7.4" r="1.35" fill="#FFFFFF"/><circle cx="14" cy="7.4" r="1.35" fill="#FFFFFF"/><circle cx="10.2" cy="7.5" r="0.65" fill="#0F172A"/><circle cx="13.8" cy="7.5" r="0.65" fill="#0F172A"/><path d="M9.6 9.6c1.2-.8 3.6-.8 4.8 0-.8 1.5-1.6 2-2.4 2s-1.6-.5-2.4-2z" fill="#F59E0B"/><ellipse cx="8.6" cy="20.4" rx="2.5" ry="1.3" fill="#F59E0B"/><ellipse cx="15.4" cy="20.4" rx="2.5" ry="1.3" fill="#F59E0B"/></svg>`,
	},
	// Custom executable path emblem (distinct folder-path + terminal badge).
	"shell-custom": {
		isColor: true,
		svgXML:  `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24" width="24" height="24"><rect x="2" y="3" width="20" height="18" rx="4" fill="#312E81" stroke="#818CF8" stroke-width="1.2"/><path d="M6.8 9.2L10.3 12l-3.5 2.8" fill="none" stroke="#F8FAFC" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round"/><line x1="11.8" y1="15" x2="15.4" y2="15" stroke="#C7D2FE" stroke-width="1.8" stroke-linecap="round"/><circle cx="17.8" cy="7.2" r="3.4" fill="#F59E0B" stroke="#312E81" stroke-width="1.1"/><circle cx="17.8" cy="7.2" r="1.1" fill="#312E81"/></svg>`,
	},
}

// DetectBrand normalizes provider/model/channel hints into a brand icon slug or "tangbao".
func DetectBrand(hints ...string) string {
	ensureAILogoCatalog()
	for _, raw := range hints {
		s := strings.ToLower(strings.TrimSpace(raw))
		if s == "" {
			continue
		}
		if brand := detectBrandOne(s); brand != "" {
			return brand
		}
		if ailogoIDSet[s] {
			return s
		}
	}
	return ""
}

func detectBrandOne(s string) string {
	switch {
	case s == "shell-custom" || s == "__custom__" || strings.Contains(s, "自定义路径") || strings.Contains(s, "custom shell"):
		return "shell-custom"
	case s == "shell-git-bash" || strings.Contains(s, "git bash") || strings.Contains(s, "git-bash"):
		return "shell-git-bash"
	case s == "shell-msys2" || strings.Contains(s, "msys2"):
		return "shell-msys2"
	case s == "shell-cygwin" || strings.Contains(s, "cygwin"):
		return "shell-cygwin"
	case s == "shell-nu" || s == "nu" || strings.Contains(s, "nushell") || strings.Contains(s, "nu.exe"):
		return "shell-nu"
	case s == "shell-fish" || strings.Contains(s, "fish.exe") || containsWholeWord(s, "fish"):
		return "shell-fish"
	case s == "shell-zsh" || strings.Contains(s, "zsh.exe") || containsWholeWord(s, "zsh"):
		return "shell-zsh"
	case s == "shell-powershell" || strings.Contains(s, "windows powershell") || strings.Contains(s, "powershell.exe"):
		return "shell-powershell"
	case s == "shell-pwsh" || strings.Contains(s, "powershell 7") || strings.Contains(s, "powershell") || containsWholeWord(s, "pwsh"):
		return "shell-pwsh"
	case s == "shell-cmd" || strings.Contains(s, "cmd.exe") || strings.Contains(s, "命令提示符") || containsWholeWord(s, "cmd"):
		return "shell-cmd"
	case s == "shell-bash" || strings.Contains(s, "bash.exe") || containsWholeWord(s, "bash"):
		return "shell-bash"
	case s == "shell-wsl" || strings.Contains(s, "wsl.exe") || containsWholeWord(s, "wsl"):
		return "shell-wsl"
	case strings.Contains(s, "tangbao") || strings.Contains(s, "糖包") || strings.Contains(s, "tangma") || strings.Contains(s, "糖码"):
		return "tangbao"
	case strings.Contains(s, "antigravity") || containsBoundedToken(s, "agy"):
		return "antigravity"
	case strings.Contains(s, "claude-code") || strings.Contains(s, "claudecode") || strings.Contains(s, "claude code"):
		return "claudecode"
	case strings.Contains(s, "codex"):
		return "codex"
	case strings.Contains(s, "anthropic") || strings.Contains(s, "claude") || strings.Contains(s, "messages") ||
		containsWholeWord(s, "opus") || containsWholeWord(s, "sonnet") || containsWholeWord(s, "haiku") ||
		containsWholeWord(s, "fable"):
		return "claude"
	case strings.Contains(s, "workbuddy") || strings.Contains(s, "work-buddy") || strings.Contains(s, "work buddy") ||
		strings.Contains(s, "codebuddy") || strings.Contains(s, "code-buddy") || strings.Contains(s, "code buddy"):
		return "codebuddy"
	case strings.Contains(s, "oh-my-pi") || strings.Contains(s, "oh my pi") || strings.Contains(s, "oh_my_pi") || strings.Contains(s, "ohmpi") || containsWholeWord(s, "omp"):
		return "omp"
	case containsWholeWord(s, "pi") || strings.Contains(s, "pi-agent") || strings.Contains(s, "pi-coding"):
		return "pi"
	case strings.Contains(s, "githubcopilot") || strings.Contains(s, "github-copilot") || strings.Contains(s, "github copilot") ||
		(strings.Contains(s, "copilot") && !strings.Contains(s, "microsoft") && !strings.Contains(s, "m365") && !strings.Contains(s, "office")):
		return "githubcopilot"
	case strings.Contains(s, "copilot"):
		return "copilot"
	case strings.Contains(s, "qodercn") || strings.Contains(s, "qoder-cn") || strings.Contains(s, "qoder cn") || strings.Contains(s, "qoder") || strings.Contains(s, "qfmodel"):
		return "qoder"
	case strings.Contains(s, "llama") || strings.Contains(s, "meta-llama") || strings.Contains(s, "metaai") || containsWholeWord(s, "meta"):
		return "meta"
	case strings.Contains(s, "cohere") || strings.Contains(s, "command-r") || strings.Contains(s, "command-a"):
		return "cohere"
	case strings.Contains(s, "doubao") || strings.Contains(s, "bytedance"):
		return "doubao"
	case strings.Contains(s, "hunyuan") || strings.HasPrefix(s, "hy4") || containsWholeWord(s, "hy4"):
		return "hunyuan"
	case strings.Contains(s, "stepfun") || strings.Contains(s, "step-"):
		return "stepfun"
	case strings.Contains(s, "01-ai") || strings.Contains(s, "zeroone") || strings.HasPrefix(s, "yi-") || containsWholeWord(s, "yi"):
		return "yi"
	case strings.Contains(s, "baichuan"):
		return "baichuan"
	case strings.Contains(s, "spark") || strings.Contains(s, "xfyun"):
		return "spark"
	case strings.Contains(s, "perplexity") || containsWholeWord(s, "sonar"):
		return "perplexity"
	case strings.Contains(s, "huggingface") || strings.Contains(s, "hugging-face"):
		return "huggingface"
	case strings.Contains(s, "gemini"):
		return "gemini"
	case strings.Contains(s, "opencode"):
		return "opencode"
	case strings.Contains(s, "deepseek"):
		return "deepseek"
	case strings.Contains(s, "qwen") || strings.Contains(s, "tongyi"):
		return "qwen"
	case strings.Contains(s, "kimi"):
		return "kimi"
	case strings.Contains(s, "moonshot"):
		return "moonshot"
	case strings.Contains(s, "glm") || strings.Contains(s, "zhipu"):
		return "zhipu"
	case strings.Contains(s, "grok") || strings.Contains(s, "xai"):
		return "grok"
	case strings.Contains(s, "groq"):
		return "groq"
	case strings.Contains(s, "mistral"):
		return "mistral"
	case strings.Contains(s, "minimax"):
		return "minimax"
	case strings.Contains(s, "cursor"):
		return "cursor"
	case strings.Contains(s, "cline"):
		return "cline"
	case strings.Contains(s, "windsurf"):
		return "windsurf"
	case strings.Contains(s, "goose"):
		return "goose"
	case strings.Contains(s, "kilocode") || containsBoundedToken(s, "kilo"):
		return "kilocode"
	case containsBoundedToken(s, "amp"):
		return "amp"
	case strings.Contains(s, "openai") ||
		strings.Contains(s, "gpt") ||
		strings.Contains(s, "responses") ||
		containsBoundedToken(s, "o1") ||
		containsBoundedToken(s, "o3") ||
		containsBoundedToken(s, "o4"):
		return "openai"
	case strings.Contains(s, "ollama"):
		return "ollama"
	case strings.Contains(s, "openrouter"):
		return "openrouter"
	case strings.Contains(s, "bedrock"):
		return "bedrock"
	case strings.Contains(s, "aws"):
		return "aws"
	case strings.Contains(s, "google"):
		return "google"
	default:
		return ""
	}
}

func containsWholeWord(s, token string) bool {
	if token == "" {
		return false
	}
	start := 0
	for {
		idx := strings.Index(s[start:], token)
		if idx < 0 {
			return false
		}
		abs := start + idx
		leftOK := abs == 0 || !isASCIIAlnum(s[abs-1])
		rightPos := abs + len(token)
		rightOK := rightPos >= len(s) || !isASCIIAlnum(s[rightPos])
		if leftOK && rightOK {
			return true
		}
		start = abs + 1
	}
}

func containsBoundedToken(s, token string) bool {
	if token == "" {
		return false
	}
	start := 0
	for {
		idx := strings.Index(s[start:], token)
		if idx < 0 {
			return false
		}
		abs := start + idx
		leftOK := abs == 0 || !isASCIIAlnum(s[abs-1])
		rightPos := abs + len(token)
		rightOK := rightPos >= len(s) || !isASCIIDigit(s[rightPos])
		if leftOK && rightOK {
			return true
		}
		start = abs + 1
	}
}

func isASCIIAlnum(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9')
}

func isASCIIDigit(b byte) bool {
	return b >= '0' && b <= '9'
}

// BrandIcon renders the detected AI provider/model vector emblem at size DIPs.
// Color SVGs render untinted in their own colors via ui.Image; mono SVGs tint
// with pal.TextPrimary via ui.Icon; unknown brands fall back to CDS vector icons.
func BrandIcon(c *ui.Context, pal Palette, size float32, hints ...string) ui.Element {
	return BrandIconWithFallback(c, pal, size, "model", pal.TextSecondary, pal.TextPrimary, hints...)
}

// IconDisplayLabel returns a concise human-readable label for a stored icon ID.
func IconDisplayLabel(iconID string) string {
	s := strings.TrimSpace(iconID)
	if after, ok := strings.CutPrefix(strings.ToLower(s), "cds:"); ok {
		return after
	}
	return s
}

func parseCDSIconHint(raw string) (string, bool) {
	s := strings.ToLower(strings.TrimSpace(raw))
	if after, ok := strings.CutPrefix(s, "cds:"); ok {
		if Icon(after) != nil {
			return after, true
		}
	}
	return "", false
}

// BrandIconWithFallback renders a matching AI brand/agent vector SVG logo for
// hints when recognized, or falls back to the named CDS vector icon tinted with
// fallbackColor. Mono brand SVGs tint with monoTint (or pal.TextPrimary if empty).
func BrandIconWithFallback(
	c *ui.Context,
	pal Palette,
	size float32,
	fallbackIcon string,
	fallbackColor ui.Color,
	monoTint ui.Color,
	hints ...string,
) ui.Element {
	if size <= 0 {
		size = IconSizeMD
	}
	if fallbackIcon == "" {
		fallbackIcon = "model"
	}
	if fallbackColor.A == 0 {
		fallbackColor = pal.TextSecondary
	}
	if monoTint.A == 0 {
		monoTint = pal.TextPrimary
	}
	for _, raw := range hints {
		if name, ok := parseCDSIconHint(raw); ok {
			return IconView(c, name, size, fallbackColor)
		}
		break // Only treat explicit first hint (e.g. engine.Icon) as a direct CDS icon override.
	}
	brand := DetectBrand(hints...)
	if brand == "tangbao" {
		return IconView(c, "tangbao", size, pal.Brand)
	}
	if brand == "" {
		if len(hints) > 0 {
			if name := strings.ToLower(strings.TrimSpace(hints[0])); name != "" && Icon(name) != nil {
				return IconView(c, name, size, fallbackColor)
			}
		}
		return IconView(c, fallbackIcon, size, fallbackColor)
	}

	entry := resolveBrandIcon(brand)
	if entry.svg == nil {
		return IconView(c, fallbackIcon, size, fallbackColor)
	}
	if entry.isColor {
		return ui.Image(c, entry.svg).Size(size, size).Shrink(0)
	}
	return ui.Icon(c, entry.svg).Size(size, size).Shrink(0).TextColor(monoTint)
}

// HasBrandIcon reports whether hints resolve to a known brand SVG emblem or explicit cds: icon.
func HasBrandIcon(hints ...string) bool {
	if len(hints) > 0 {
		if _, ok := parseCDSIconHint(hints[0]); ok {
			return true
		}
	}
	brand := DetectBrand(hints...)
	if brand == "" {
		return false
	}
	if brand == "tangbao" {
		return true
	}
	return resolveBrandIcon(brand).svg != nil
}

func resolveBrandIcon(brand string) brandCacheEntry {
	if v, ok := brandIconCache.Load(brand); ok {
		return v.(brandCacheEntry)
	}
	var entry brandCacheEntry
	if def, ok := customBrandSVGs[brand]; ok {
		if svg, err := ui.ParseSVG([]byte(def.svgXML)); err == nil && svg != nil {
			entry = brandCacheEntry{svg: svg, isColor: def.isColor}
		}
	}
	if entry.svg == nil {
		if svg, err := ailogo.Parse(brand, ailogo.Color); err == nil && svg != nil {
			entry = brandCacheEntry{svg: svg, isColor: true}
		} else if svg, err := ailogo.Parse(brand, ailogo.Mono); err == nil && svg != nil {
			entry = brandCacheEntry{svg: svg, isColor: false}
		}
	}
	actual, _ := brandIconCache.LoadOrStore(brand, entry)
	return actual.(brandCacheEntry)
}
