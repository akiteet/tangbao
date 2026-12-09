package cds

import (
	"path/filepath"
	"slices"
	"strings"

	"github.com/egoist/mygo/ui"
)

const (
	matSVGOpen  = `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24" width="24" height="24">`
	matSVGClose = `</svg>`
)

func mustMaterialSVG(body string) *ui.SVG {
	return ui.MustParseSVG([]byte(matSVGOpen + body + matSVGClose))
}

// materialFolderClosed builds a Material Icon Theme closed folder with optional bottom-right emblem.
func materialFolderClosed(baseColor, emblem string) *ui.SVG {
	body := `<path fill="` + baseColor + `" d="M10 4H4c-1.1 0-2 .9-2 2v12c0 1.1.9 2 2 2h16c1.1 0 2-.9 2-2V8c0-1.1-.9-2-2-2h-8l-2-2z"/>`
	if emblem != "" {
		body += emblem
	}
	return mustMaterialSVG(body)
}

// materialFolderOpen builds a Material Icon Theme open folder with lighter front flap and optional emblem.
func materialFolderOpen(backColor, flapColor, emblem string) *ui.SVG {
	body := `<path fill="` + backColor + `" d="M10 4H4c-1.1 0-2 .9-2 2v12c0 1.1.9 2 2 2h16c1.1 0 2-.9 2-2V8c0-1.1-.9-2-2-2h-8l-2-2z"/>` +
		`<path fill="` + flapColor + `" d="M2.6 18.6L4.9 10.5c.2-.6.8-1 1.4-1h14.6c.9 0 1.5.8 1.3 1.7l-2 7.5c-.2.8-.9 1.3-1.7 1.3H4c-.9 0-1.6-.6-1.4-1.4z"/>`
	if emblem != "" {
		body += emblem
	}
	return mustMaterialSVG(body)
}

// Folder badge emblems (positioned cleanly in bottom-right quadrant 11..23 x 11..23).
const (
	emblemCode     = `<g fill="#E8F5E9"><path d="M14.6 13.4L11.8 16l2.8 2.6-.9.9-3.7-3.5 3.7-3.5.9.9zm4.8 0l.9-.9 3.7 3.5-3.7 3.5-.9-.9 2.8-2.6-2.8-2.6z"/><path d="M17.5 12.6l-1.9 6.8-.9-.3 1.9-6.8.9.3z"/></g>`
	emblemTerminal = `<rect x="11" y="12" width="12" height="10" rx="2" fill="#004D40"/><path fill="none" stroke="#80CBC4" stroke-width="1.5" stroke-linecap="round" stroke-linejoin="round" d="M13.5 15l2 2-2 2M17.5 19h3"/>`
	emblemPkg      = `<path fill="#FBE9E7" d="M17.5 11.5L12 14.3v5.4l5.5 2.8 5.5-2.8v-5.4l-5.5-2.8zm0 1.4l3.9 2-3.9 2-3.9-2 3.9-2zm-4.2 3.1l3.6 1.8v3.6l-3.6-1.8V16zm8.4 0v3.6l-3.6 1.8v-3.6l3.6-1.8z"/>`
	emblemDocs     = `<rect x="12" y="11.5" width="10" height="11" rx="1.4" fill="#E1F5FE"/><path fill="#0277BD" d="M14 14.2h6v1.2h-6zm0 2.5h6v1.2h-6zm0 2.5h4v1.2h-4z"/>`
	emblemTest     = `<path fill="#E0F2F1" d="M15 11.5h5v1.3h-.9v2.9l2.9 4.9c.4.7-.1 1.6-.9 1.6h-7.2c-.8 0-1.3-.9-.9-1.6l2.9-4.9v-2.9H15v-1.3z"/><path fill="#00897B" d="M15.1 18.8h4.8l1.2 2h-7.2l1.2-2z"/>`
	emblemAssets   = `<rect x="11.5" y="12" width="11.5" height="9.5" rx="1.5" fill="#E0F2F1"/><circle cx="14.5" cy="15" r="1.3" fill="#00796B"/><polygon points="12.5,20.5 16,16.5 18.3,18.8 19.8,17.2 22,20.5" fill="#00897B"/>`
	emblemConfig   = `<circle cx="17.5" cy="17" r="4.6" fill="#006064"/><circle cx="17.5" cy="17" r="2.1" fill="#B2EBF2"/><path stroke="#B2EBF2" stroke-width="1.4" stroke-linecap="round" d="M17.5 11.6v1.5M17.5 20.9v1.5M12.1 17h1.5M21.4 17h1.5M13.7 13.2l1.1 1.1M20.2 19.7l1.1 1.1M21.3 13.2l-1.1 1.1M14.8 19.7l-1.1 1.1"/>`
	emblemDist     = `<circle cx="17.5" cy="17" r="5" fill="#BF360C"/><polygon points="17.5,13.5 20.8,15.3 20.8,18.7 17.5,20.5 14.2,18.7 14.2,15.3" fill="#FFCCBC"/>`
	emblemScripts  = `<rect x="11.5" y="12" width="11.5" height="9.5" rx="1.5" fill="#283593"/><path fill="none" stroke="#C5CAE9" stroke-width="1.5" stroke-linecap="round" stroke-linejoin="round" d="M14 15.2l2 1.8-2 1.8M17.5 18.8h3"/>`
	emblemAdapters = `<circle cx="17.5" cy="17" r="5" fill="#6A1B9A"/><path fill="#F3E5F5" d="M16.4 13.5h2.2v2.2h2.2v2.2h-2.2v2.2h-2.2v-2.2h-2.2v-2.2h2.2z"/>`
	emblemUI       = `<rect x="12" y="12" width="4.8" height="4.8" rx="1" fill="#E3F2FD"/><rect x="18" y="12" width="4.8" height="4.8" rx="1" fill="#BBDEFB"/><rect x="12" y="17.8" width="10.8" height="4.2" rx="1" fill="#E3F2FD"/>`
	emblemVendor   = `<rect x="12" y="12.5" width="3" height="9" rx="0.7" fill="#EFEBE9"/><rect x="16" y="11.5" width="3" height="10" rx="0.7" fill="#D7CCC8"/><rect x="20" y="13.5" width="2.8" height="8" rx="0.7" fill="#EFEBE9"/>`
	emblemNode     = `<polygon points="17.5,11.8 22.2,14.5 22.2,19.8 17.5,22.5 12.8,19.8 12.8,14.5" fill="#33691E"/><polygon points="17.5,13.8 20.4,15.5 20.4,18.8 17.5,20.5 14.6,18.8 14.6,15.5" fill="#DCEDC8"/>`
	emblemGit      = `<polygon points="17.5,11.5 23,17 17.5,22.5 12,17" fill="#BF360C"/><circle cx="16.2" cy="15.8" r="1.1" fill="#FFCCBC"/><circle cx="19.2" cy="17.4" r="1.1" fill="#FFCCBC"/><circle cx="16.2" cy="19.2" r="1.1" fill="#FFCCBC"/><path stroke="#FFCCBC" stroke-width="1.1" d="M16.2 15.8v3.4M16.2 15.8l3 1.6"/>`
	emblemGithub   = `<circle cx="17.5" cy="17" r="5" fill="#263238"/><circle cx="17.5" cy="16.4" r="2.3" fill="#ECEFF1"/><path fill="#ECEFF1" d="M14.8 20.2c.6-1.3 1.6-1.9 2.7-1.9s2.1.6 2.7 1.9c-.8.7-1.7 1.1-2.7 1.1s-1.9-.4-2.7-1.1z"/>`
	emblemVSCode   = `<polygon points="19.8,12 22.2,13.2 22.2,20.8 19.8,22 14.2,17" fill="#0D47A1"/><polygon points="13.2,14.4 19.8,12 19.8,15.2 15.2,17 19.8,18.8 19.8,22 13.2,19.6 14.8,17" fill="#BBDEFB"/>`
)

// materialIconRegistry holds the complete Material Icon Theme multi-color SVG set
// parsed once at package init for zero per-frame parsing overhead.
var materialIconRegistry = map[string]*ui.SVG{
	// ---------- Folders (closed & open) ----------
	"folder":               materialFolderClosed("#90A4AE", ""),
	"folder-open":          materialFolderOpen("#78909C", "#B0BEC5", ""),
	"folder-src":           materialFolderClosed("#4CAF50", emblemCode),
	"folder-src-open":      materialFolderOpen("#388E3C", "#66BB6A", emblemCode),
	"folder-cmd":           materialFolderClosed("#009688", emblemTerminal),
	"folder-cmd-open":      materialFolderOpen("#00796B", "#4DB6AC", emblemTerminal),
	"folder-pkg":           materialFolderClosed("#FF7043", emblemPkg),
	"folder-pkg-open":      materialFolderOpen("#E64A19", "#FF8A65", emblemPkg),
	"folder-docs":          materialFolderClosed("#0288D1", emblemDocs),
	"folder-docs-open":     materialFolderOpen("#0277BD", "#29B6F6", emblemDocs),
	"folder-test":          materialFolderClosed("#00BFA5", emblemTest),
	"folder-test-open":     materialFolderOpen("#00897B", "#26A69A", emblemTest),
	"folder-assets":        materialFolderClosed("#26A69A", emblemAssets),
	"folder-assets-open":   materialFolderOpen("#00897B", "#4DB6AC", emblemAssets),
	"folder-config":        materialFolderClosed("#00ACC1", emblemConfig),
	"folder-config-open":   materialFolderOpen("#00838F", "#26C6DA", emblemConfig),
	"folder-dist":          materialFolderClosed("#E64A19", emblemDist),
	"folder-dist-open":     materialFolderOpen("#BF360C", "#FF7043", emblemDist),
	"folder-scripts":       materialFolderClosed("#5C6BC0", emblemScripts),
	"folder-scripts-open":  materialFolderOpen("#3949AB", "#7986CB", emblemScripts),
	"folder-adapters":      materialFolderClosed("#AB47BC", emblemAdapters),
	"folder-adapters-open": materialFolderOpen("#8E24AA", "#BA68C8", emblemAdapters),
	"folder-ui":            materialFolderClosed("#42A5F5", emblemUI),
	"folder-ui-open":       materialFolderOpen("#1E88E5", "#64B5F6", emblemUI),
	"folder-vendor":        materialFolderClosed("#8D6E63", emblemVendor),
	"folder-vendor-open":   materialFolderOpen("#6D4C41", "#A1887F", emblemVendor),
	"folder-node":          materialFolderClosed("#689F38", emblemNode),
	"folder-node-open":     materialFolderOpen("#558B2F", "#8BC34A", emblemNode),
	"folder-git":           materialFolderClosed("#F4511E", emblemGit),
	"folder-git-open":      materialFolderOpen("#D84315", "#FF7043", emblemGit),
	"folder-github":        materialFolderClosed("#546E7A", emblemGithub),
	"folder-github-open":   materialFolderOpen("#37474F", "#78909C", emblemGithub),
	"folder-vscode":        materialFolderClosed("#1E88E5", emblemVSCode),
	"folder-vscode-open":   materialFolderOpen("#1565C0", "#42A5F5", emblemVSCode),

	// ---------- Languages ----------
	// Go (#00ADD8 cyan speed lines + bold G-O silhouette)
	"file-go": mustMaterialSVG(
		`<path fill="#00ADD8" d="M2.2 10.2h3.4c.3 0 .5.2.4.5l-.2.6c-.1.2-.3.4-.5.4H1.9c-.3 0-.5-.2-.4-.5l.2-.6c.1-.2.3-.4.5-.4z"/>` +
			`<path fill="#00ADD8" d="M1.2 12.6h4.2c.3 0 .5.2.4.5l-.2.6c-.1.2-.3.4-.5.4H.9c-.3 0-.5-.2-.4-.5l.2-.6c.1-.2.3-.4.5-.4z"/>` +
			`<path fill="#00ADD8" d="M3 15h2.8c.3 0 .5.2.4.5l-.2.6c-.1.2-.3.4-.5.4H2.7c-.3 0-.5-.2-.4-.5l.2-.6c.1-.2.3-.4.5-.4z"/>` +
			`<path fill="#00ADD8" d="M12.2 7.2c-3 0-5.2 2.2-5.2 5s2.1 4.9 5 4.9c2.7 0 4.5-1.7 4.7-4.3v-1.2h-4.6v2h2.4c-.3 1-1.2 1.6-2.4 1.6-1.7 0-2.9-1.2-2.9-3s1.2-3 2.9-3c1 0 1.8.4 2.3 1.1l1.6-1.4c-.9-1.1-2.2-1.7-3.8-1.7z"/>` +
			`<circle cx="19.6" cy="12.2" r="3.6" fill="none" stroke="#00ADD8" stroke-width="2.1"/>`,
	),

	// Go module (go.mod / go.sum)
	"file-go-mod": mustMaterialSVG(
		`<path fill="#00ADD8" d="M14 2H6c-1.1 0-2 .9-2 2v16c0 1.1.9 2 2 2h12c1.1 0 2-.9 2-2V8l-6-6z"/>` +
			`<path fill="#80DEEA" d="M14 2v6h6l-6-6z"/>` +
			`<circle cx="12" cy="14.5" r="3.2" fill="none" stroke="#FFFFFF" stroke-width="1.8"/>` +
			`<circle cx="17.5" cy="17.5" r="3.2" fill="#EC407A"/>`,
	),

	// TypeScript (#3178C6 square + crisp vector TS)
	"file-ts": mustMaterialSVG(
		`<rect x="2.5" y="2.5" width="19" height="19" rx="2.4" fill="#3178C6"/>` +
			`<path fill="#FFFFFF" d="M6.2 11.2h6v1.8h-2.1v6.2H8.3V13H6.2v-1.8zm11.9 1.6c-.4-.3-1-.5-1.7-.5-.9 0-1.4.4-1.4.9 0 .6.6.9 1.7 1.3 1.6.5 2.4 1.2 2.4 2.5 0 1.6-1.3 2.6-3.2 2.6-1.2 0-2.3-.4-3-1l.9-1.4c.6.5 1.3.8 2.1.8.9 0 1.4-.3 1.4-.9 0-.6-.5-.9-1.7-1.3-1.5-.5-2.3-1.2-2.3-2.5 0-1.5 1.2-2.5 3-2.5 1 0 2 .3 2.6.8l-.8 1.2z"/>`,
	),

	// React TSX / JSX (#61DAFB atom)
	"file-react": mustMaterialSVG(
		`<circle cx="12" cy="12" r="2.1" fill="#61DAFB"/>` +
			`<ellipse cx="12" cy="12" rx="9.5" ry="3.8" fill="none" stroke="#61DAFB" stroke-width="1.5"/>` +
			`<ellipse cx="12" cy="12" rx="9.5" ry="3.8" fill="none" stroke="#61DAFB" stroke-width="1.5" transform="rotate(60 12 12)"/>` +
			`<ellipse cx="12" cy="12" rx="9.5" ry="3.8" fill="none" stroke="#61DAFB" stroke-width="1.5" transform="rotate(120 12 12)"/>`,
	),

	// JavaScript (#F7DF1E yellow square + dark vector JS)
	"file-js": mustMaterialSVG(
		`<rect x="2.5" y="2.5" width="19" height="19" rx="2.4" fill="#F7DF1E"/>` +
			`<path fill="#262626" d="M11.6 11.2v5.3c0 1.9-1.1 2.9-2.8 2.9-1.1 0-1.9-.4-2.5-1.1l1.2-1.2c.3.4.7.7 1.2.7.7 0 1.1-.4 1.1-1.3v-5.3h1.8zm6.7 1.6c-.4-.3-1-.5-1.7-.5-.8 0-1.3.3-1.3.8 0 .6.6.9 1.6 1.2 1.6.5 2.4 1.2 2.4 2.5 0 1.6-1.2 2.6-3.1 2.6-1.2 0-2.3-.4-3-1.1l1-1.3c.6.5 1.3.8 2 .8.9 0 1.3-.3 1.3-.9 0-.6-.5-.9-1.6-1.2-1.5-.5-2.3-1.2-2.3-2.5 0-1.5 1.2-2.4 2.9-2.4 1 0 1.9.3 2.6.8l-.8 1.2z"/>`,
	),

	// Python (#3776AB blue + #FFD43B yellow)
	"file-py": mustMaterialSVG(
		`<path fill="#3776AB" d="M11.9 2.5c-4.4 0-4.1 1.9-4.1 1.9v2h4.2v.6H6.1S3.3 6.7 3.3 11.1c0 4.4 2.4 4.2 2.4 4.2h1.4v-2s-.1-2.4 2.4-2.4h4.1s2.3 0 2.3-2.2V4.8s.4-2.3-4-2.3z"/>` +
			`<circle cx="9.6" cy="5.2" r="0.9" fill="#FFFFFF"/>` +
			`<path fill="#FFD43B" d="M12.1 21.5c4.4 0 4.1-1.9 4.1-1.9v-2H12v-.6h5.9s2.8.3 2.8-4.1c0-4.4-2.4-4.2-2.4-4.2h-1.4v2s.1 2.4-2.4 2.4h-4.1s-2.3 0-2.3 2.2v3.9s-.4 2.3 4 2.3z"/>` +
			`<circle cx="14.4" cy="18.8" r="0.9" fill="#FFFFFF"/>`,
	),

	// Rust (#DEA584 gear)
	"file-rust": mustMaterialSVG(
		`<circle cx="12" cy="12" r="7.5" fill="none" stroke="#DEA584" stroke-width="2.4"/>` +
			`<circle cx="12" cy="12" r="3.2" fill="#DEA584"/>` +
			`<path stroke="#DEA584" stroke-width="2.2" stroke-linecap="round" d="M12 2.2v2.4M12 19.4v2.4M2.2 12h2.4M19.4 12h2.4M5.1 5.1l1.7 1.7M17.2 17.2l1.7 1.7M18.9 5.1l-1.7 1.7M6.8 17.2l-1.7 1.7"/>`,
	),

	// C (#5C6BC0 hexagon)
	"file-c": mustMaterialSVG(
		`<polygon points="12,2 21,7 21,17 12,22 3,17 3,7" fill="#5C6BC0"/>` +
			`<path fill="none" stroke="#FFFFFF" stroke-width="2.5" stroke-linecap="round" d="M15.8 9.2A4.6 4.6 0 1 0 15.8 14.8"/>`,
	),

	// C++ (#00599C hexagon + plus signs)
	"file-cpp": mustMaterialSVG(
		`<polygon points="12,2 21,7 21,17 12,22 3,17 3,7" fill="#00599C"/>` +
			`<path fill="none" stroke="#FFFFFF" stroke-width="2.2" stroke-linecap="round" d="M13.2 9.4A3.8 3.8 0 1 0 13.2 14.6"/>` +
			`<path stroke="#FFFFFF" stroke-width="1.5" stroke-linecap="round" d="M15.3 10.6v2.8M13.9 12h2.8M18.7 10.6v2.8M17.3 12h2.8"/>`,
	),

	// Java (#E53935 cup + #42A5F5 steam)
	"file-java": mustMaterialSVG(
		`<path fill="none" stroke="#42A5F5" stroke-width="1.6" stroke-linecap="round" d="M9.5 4c1 1.2-1 2.4 0 3.6M13.5 3.2c1 1.4-1 2.8 0 4.2"/>` +
			`<path fill="#E53935" d="M5 10h11v5.5c0 2.5-2 4.5-4.5 4.5h-2C7 20 5 18 5 15.5V10z"/>` +
			`<path fill="none" stroke="#E53935" stroke-width="1.8" d="M16 11.2h2c1.2 0 2 .9 2 2s-.8 2-2 2h-2"/>` +
			`<rect x="4" y="20.5" width="13.5" height="1.6" rx="0.8" fill="#42A5F5"/>`,
	),

	// Ruby (#CC342D gem)
	"file-ruby": mustMaterialSVG(
		`<polygon points="6,4 18,4 22,9.5 12,21 2,9.5" fill="#CC342D"/>` +
			`<polygon points="6,4 18,4 15.5,9.5 8.5,9.5" fill="#EF5350"/>` +
			`<polygon points="8.5,9.5 15.5,9.5 12,21" fill="#E53935"/>`,
	),

	// PHP (#777BB4 oval)
	"file-php": mustMaterialSVG(
		`<ellipse cx="12" cy="12" rx="10" ry="6.5" fill="#777BB4"/>` +
			`<path fill="none" stroke="#FFFFFF" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round" d="M8.5 9.5L5.8 12l2.7 2.5M15.5 9.5L18.2 12l-2.7 2.5M13 9l-2 6"/>`,
	),

	// Swift (#F05138)
	"file-swift": mustMaterialSVG(
		`<rect x="2.5" y="2.5" width="19" height="19" rx="4.5" fill="#F05138"/>` +
			`<path fill="#FFFFFF" d="M17.8 15.6c.7-1.6.5-3.8-.8-5.7-.9-1.3-2.1-2.3-3.4-3 .7 1.3.9 2.7.4 4-1.7-1.2-3.5-2.6-4.9-4.1.9 1.9 2.2 3.6 3.7 5-1.9-.9-3.9-2.2-5.5-3.8 1 2.2 2.9 4.2 5.3 5.4-1.8.4-3.7.2-5.5-.7 1.7 2.2 4.6 3.3 7.5 2.9 1.2-.2 2.2-.1 3.1.8.3.3.7.1.6-.3-.1-.2-.3-.4-.5-.5z"/>`,
	),

	// Kotlin (#7F52FF + #FF8F00)
	"file-kotlin": mustMaterialSVG(
		`<polygon points="3,3 21,3 12,12 21,21 3,21" fill="#7F52FF"/>` +
			`<polygon points="3,3 13,3 3,13" fill="#0095D5"/>` +
			`<polygon points="12,12 21,3 21,3 12,12 3,21 21,21" fill="#FF8F00" fill-opacity="0.85"/>`,
	),

	// Zig (#F7A41D)
	"file-zig": mustMaterialSVG(
		`<path fill="#F7A41D" d="M3 6h10l-4 3H6v6h3l-3 3H3V6zm18 12H11l4-3h3V9h-3l3-3h3v12z"/>` +
			`<polygon points="16.5,5 19.5,5 7.5,19 4.5,19" fill="#F7A41D"/>`,
	),

	// Lua (#42A5F5 moon)
	"file-lua": mustMaterialSVG(
		`<circle cx="11.5" cy="12.5" r="7.5" fill="#1E88E5"/>` +
			`<circle cx="14.2" cy="9.8" r="2.2" fill="#FFFFFF"/>` +
			`<circle cx="19.5" cy="5.5" r="2" fill="#42A5F5"/>`,
	),

	// Dart (#0175C2 + #13B9FD)
	"file-dart": mustMaterialSVG(
		`<polygon points="6,6 15,3 21,9 21,18 12,21 6,15" fill="#0175C2"/>` +
			`<polygon points="6,6 15,3 15,15 6,15" fill="#13B9FD"/>` +
			`<polygon points="6,15 15,15 21,18 12,21" fill="#29B6F6"/>`,
	),

	// ---------- Web & Style ----------
	// HTML5 (#E44D26 shield)
	"file-html": mustMaterialSVG(
		`<polygon points="3.5,3 20.5,3 19,18.8 12,21 5,18.8" fill="#E44D26"/>` +
			`<polygon points="12,4.6 18.8,4.6 17.6,17.6 12,19.3" fill="#F16529"/>` +
			`<path fill="#FFFFFF" d="M7.5 7.5h9l-.3 2.2H9.9l.2 2h5.9l-.6 5-3.4 1-3.4-1-.2-2.4h2.1l.1 1 1.4.4 1.4-.4.2-1.8H8.1l-.6-6z"/>`,
	),

	// CSS3 (#42A5F5 shield)
	"file-css": mustMaterialSVG(
		`<polygon points="3.5,3 20.5,3 19,18.8 12,21 5,18.8" fill="#1E88E5"/>` +
			`<polygon points="12,4.6 18.8,4.6 17.6,17.6 12,19.3" fill="#42A5F5"/>` +
			`<path fill="#FFFFFF" d="M7.5 7.5h9l-.4 2.2h-4.3l-.1 1.7h4.2l-.5 5.2-3.4 1-3.4-1-.2-2.4h2.1l.1 1 1.4.4 1.4-.4.2-1.9H8.1l.2-2h5.5l.1-1.6H7.7l-.2-2.2z"/>`,
	),

	// SCSS / Sass (#EC407A)
	"file-scss": mustMaterialSVG(
		`<circle cx="12" cy="12" r="9.2" fill="#EC407A"/>` +
			`<path fill="none" stroke="#FFFFFF" stroke-width="2" stroke-linecap="round" d="M15.2 8.8c-.7-.8-2-1.2-3.4-1-1.6.2-2.7 1.1-2.6 2.2.1 1.1 1.2 1.6 2.8 2 1.8.4 2.9 1.1 2.8 2.4-.1 1.4-1.5 2.3-3.3 2.3-1.4 0-2.6-.5-3.2-1.3"/>`,
	),

	// Vue (#41B883 + #35495E)
	"file-vue": mustMaterialSVG(
		`<polygon points="2,4 22,4 12,21" fill="#41B883"/>` +
			`<polygon points="5.8,4 18.2,4 12,14.6" fill="#35495E"/>` +
			`<polygon points="9.2,4 14.8,4 12,8.8" fill="#FFFFFF"/>`,
	),

	// Svelte (#FF3E00)
	"file-svelte": mustMaterialSVG(
		`<path fill="#FF3E00" d="M16.5 3.6c-1.8-1.1-4.3-.9-6 .4L6.8 6.6c-1.4 1-2 2.7-1.6 4.3.2.7.5 1.3 1 1.8-.4.8-.6 1.7-.4 2.6.4 1.9 2.1 3.4 4.1 3.6 1 .1 2-.1 2.8-.7l3.7-2.6c1.4-1 2-2.7 1.6-4.3-.2-.7-.5-1.3-1-1.8.4-.8.6-1.7.4-2.6-.2-1.1-.8-2.1-1.9-2.7z"/>` +
			`<path fill="#FFFFFF" d="M10.7 17.5c-1.1.1-2.1-.6-2.4-1.7-.1-.5 0-1 .2-1.4l.2-.3.4.3c.7.5 1.5.8 2.4.9h.2l-.1.3c0 .3.1.5.3.7.3.2.7.2 1 0l3.7-2.6c.4-.3.5-.8.4-1.3-.1-.4-.4-.8-.9-.8l-1.5-.2c-1.3-.2-2.4-.9-3-2-.7-1.2-.5-2.8.5-3.8l3.7-2.6c1.1-.7 2.5-.6 3.5.3.5.4.8 1 .9 1.6.1.5 0 1-.2 1.4l-.2.3-.4-.3c-.7-.5-1.5-.8-2.4-.9h-.2l.1-.3c0-.3-.1-.5-.3-.7-.3-.2-.7-.2-1 0L12.1 8c-.4.3-.5.8-.4 1.3.1.4.4.8.9.8l1.5.2c1.3.2 2.4.9 3 2 .7 1.2.5 2.8-.5 3.8l-3.7 2.6c-.7.5-1.4.8-2.2.8z"/>`,
	),

	// ---------- Data & Config ----------
	// JSON (#FBC02D curly braces)
	"file-json": mustMaterialSVG(
		`<path fill="none" stroke="#FBC02D" stroke-width="2.2" stroke-linecap="round" stroke-linejoin="round" d="M9 4.5C7 4.5 6.5 5.8 6.5 7.5v2.2c0 1.2-.8 2.3-2 2.3 1.2 0 2 1.1 2 2.3v2.2c0 1.7.5 3 2.5 3M15 4.5c2 0 2.5 1.3 2.5 3v2.2c0 1.2.8 2.3 2 2.3-1.2 0-2 1.1-2 2.3v2.2c0 1.7-.5 3-2.5 3"/>` +
			`<circle cx="12" cy="12" r="1.4" fill="#FBC02D"/>`,
	),

	// YAML (#CB171E / #EF5350)
	"file-yaml": mustMaterialSVG(
		`<rect x="3" y="4" width="6" height="3" rx="1" fill="#EF5350"/>` +
			`<rect x="11" y="4" width="10" height="3" rx="1" fill="#FFAB91"/>` +
			`<rect x="6" y="10.5" width="5.5" height="3" rx="1" fill="#CB171E"/>` +
			`<rect x="13.5" y="10.5" width="7.5" height="3" rx="1" fill="#FFAB91"/>` +
			`<rect x="6" y="17" width="6.5" height="3" rx="1" fill="#EF5350"/>` +
			`<rect x="14.5" y="17" width="6.5" height="3" rx="1" fill="#FFAB91"/>`,
	),

	// TOML (#9C4221 + #78909C brackets)
	"file-toml": mustMaterialSVG(
		`<path fill="none" stroke="#78909C" stroke-width="2.2" stroke-linecap="round" stroke-linejoin="round" d="M7.5 4.5H4.5v15h3M16.5 4.5h3v15h-3"/>` +
			`<path fill="#9C4221" d="M8.5 7.5h7v2.2h-2.4v7.3h-2.2V9.7H8.5V7.5z"/>`,
	),

	// XML (#FF7043 angle brackets)
	"file-xml": mustMaterialSVG(
		`<path fill="none" stroke="#FF7043" stroke-width="2.2" stroke-linecap="round" stroke-linejoin="round" d="M8.2 7.2L3.5 12l4.7 4.8M15.8 7.2L20.5 12l-4.7 4.8M13.5 5.5l-3 13"/>`,
	),

	// .env (#ECD53F key sliders)
	"file-env": mustMaterialSVG(
		`<rect x="3" y="4" width="18" height="16" rx="2.5" fill="#455A64"/>` +
			`<line x1="6.5" y1="9" x2="17.5" y2="9" stroke="#ECD53F" stroke-width="1.8" stroke-linecap="round"/>` +
			`<circle cx="10" cy="9" r="2" fill="#ECD53F"/>` +
			`<line x1="6.5" y1="15" x2="17.5" y2="15" stroke="#ECD53F" stroke-width="1.8" stroke-linecap="round"/>` +
			`<circle cx="14.5" cy="15" r="2" fill="#ECD53F"/>`,
	),

	// Generic config (.ini / .conf / .cfg)
	"file-config": mustMaterialSVG(
		`<circle cx="12" cy="12" r="5.5" fill="none" stroke="#78909C" stroke-width="2.4"/>` +
			`<circle cx="12" cy="12" r="2.2" fill="#B0BEC5"/>` +
			`<path stroke="#78909C" stroke-width="2.4" stroke-linecap="round" d="M12 3v2.5M12 18.5V21M3 12h2.5M18.5 12H21M5.6 5.6l1.8 1.8M16.6 16.6l1.8 1.8M18.4 5.6l-1.8 1.8M7.4 16.6l-1.8 1.8"/>`,
	),

	// SQL / Database (#FFCA28 cylinder)
	"file-sql": mustMaterialSVG(
		`<ellipse cx="12" cy="6" rx="7.5" ry="2.8" fill="#FFD54F"/>` +
			`<path fill="#FFB300" d="M4.5 6v4.8c0 1.5 3.4 2.8 7.5 2.8s7.5-1.3 7.5-2.8V6c0 1.5-3.4 2.8-7.5 2.8S4.5 7.5 4.5 6z"/>` +
			`<path fill="#FFA000" d="M4.5 11.8V17c0 1.5 3.4 2.8 7.5 2.8s7.5-1.3 7.5-2.8v-5.2c0 1.5-3.4 2.8-7.5 2.8s-7.5-1.3-7.5-2.8z"/>`,
	),

	// ---------- Docs & Media ----------
	// Markdown (#42A5F5)
	"file-md": mustMaterialSVG(
		`<rect x="2" y="5" width="20" height="14" rx="2.2" fill="none" stroke="#42A5F5" stroke-width="2"/>` +
			`<path fill="#42A5F5" d="M5.2 15.5V8.5h2l2.1 2.7 2.1-2.7h2v7h-2v-4l-2.1 2.6-2.1-2.6v4h-2zm11.8 0l-2.6-3.2h1.6V8.5h2v3.8h1.6L17 15.5z"/>`,
	),

	// Text / Log (#90A4AE)
	"file-txt": mustMaterialSVG(
		`<path fill="#90A4AE" d="M14 2H6c-1.1 0-2 .9-2 2v16c0 1.1.9 2 2 2h12c1.1 0 2-.9 2-2V8l-6-6z"/>` +
			`<path fill="#CFD8DC" d="M14 2v6h6l-6-6z"/>` +
			`<rect x="7.5" y="11.5" width="9" height="1.5" rx="0.7" fill="#FFFFFF"/>` +
			`<rect x="7.5" y="14.5" width="9" height="1.5" rx="0.7" fill="#FFFFFF"/>` +
			`<rect x="7.5" y="17.5" width="6" height="1.5" rx="0.7" fill="#FFFFFF"/>`,
	),

	// PDF (#E53935)
	"file-pdf": mustMaterialSVG(
		`<path fill="#E53935" d="M14 2H6c-1.1 0-2 .9-2 2v16c0 1.1.9 2 2 2h12c1.1 0 2-.9 2-2V8l-6-6z"/>` +
			`<path fill="#FFCDD2" d="M14 2v6h6l-6-6z"/>` +
			`<path fill="none" stroke="#FFFFFF" stroke-width="1.6" stroke-linecap="round" d="M8 17.5c1.8-1 5.8-1.6 8-1M9 17.8c1-2.2 2.4-5.2 3-7.3.5 2 1.8 4.4 3.5 5.6"/>`,
	),

	// SVG (#FFB13B + #FF7043)
	"file-svg": mustMaterialSVG(
		`<path fill="none" stroke="#FFB13B" stroke-width="2" d="M5 17C5 9.5 19 14.5 19 7"/>` +
			`<line x1="5" y1="7" x2="19" y2="17" stroke="#FF7043" stroke-width="1.4" stroke-opacity="0.7"/>` +
			`<circle cx="5" cy="17" r="2.4" fill="#FFB13B"/>` +
			`<circle cx="19" cy="7" r="2.4" fill="#FFB13B"/>` +
			`<rect x="3.4" y="5.4" width="3.2" height="3.2" rx="0.6" fill="#FF7043"/>` +
			`<rect x="17.4" y="15.4" width="3.2" height="3.2" rx="0.6" fill="#FF7043"/>`,
	),

	// Raster Image (#26A69A)
	"file-image": mustMaterialSVG(
		`<rect x="2.5" y="4" width="19" height="16" rx="2.4" fill="#26A69A"/>` +
			`<circle cx="8" cy="9.2" r="2" fill="#FFF59D"/>` +
			`<polygon points="4.5,18 10.2,11.8 14,15.6 16.4,13 19.8,18" fill="#E0F2F1"/>`,
	),

	// Audio / Video Media (#AB47BC)
	"file-media": mustMaterialSVG(
		`<circle cx="12" cy="12" r="9.2" fill="#AB47BC"/>` +
			`<polygon points="9.8,8 17,12 9.8,16" fill="#FFFFFF"/>`,
	),

	// ---------- Shell / Build / DevOps ----------
	// Shell (.sh / .bash / .zsh) (#89E051)
	"file-shell": mustMaterialSVG(
		`<rect x="2.5" y="4" width="19" height="16" rx="2.4" fill="#37474F"/>` +
			`<path fill="none" stroke="#89E051" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" d="M6.5 9l3.5 3-3.5 3M12 15.2h5.5"/>`,
	),

	// PowerShell / Batch (#42A5F5)
	"file-powershell": mustMaterialSVG(
		`<polygon points="5,4.5 21.5,4.5 19,19.5 2.5,19.5" fill="#1E88E5"/>` +
			`<path fill="none" stroke="#FFFFFF" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" d="M7.5 9.2l3.8 2.8-3.8 2.8M12.2 15.2h4.2"/>`,
	),

	// Docker (#2496ED whale + containers)
	"file-docker": mustMaterialSVG(
		`<rect x="6" y="7.5" width="2.4" height="2.2" rx="0.3" fill="#2496ED"/>` +
			`<rect x="9.1" y="7.5" width="2.4" height="2.2" rx="0.3" fill="#2496ED"/>` +
			`<rect x="12.2" y="7.5" width="2.4" height="2.2" rx="0.3" fill="#2496ED"/>` +
			`<rect x="9.1" y="4.8" width="2.4" height="2.2" rx="0.3" fill="#64B5F6"/>` +
			`<rect x="12.2" y="4.8" width="2.4" height="2.2" rx="0.3" fill="#64B5F6"/>` +
			`<path fill="#2496ED" d="M2.5 11.2h15.2c.6-1 1.6-1.4 2.5-1.1.4.8.4 1.8-.1 2.6.7.2 1.4.2 2-.1-.3 1.2-1.2 2.1-2.4 2.3-1.4 2.9-4.5 4.5-8.4 4.5-4.7 0-8.6-2.5-8.8-8.2z"/>` +
			`<circle cx="7.2" cy="14.5" r="0.9" fill="#FFFFFF"/>`,
	),

	// Makefile / CMake (#EF5350)
	"file-makefile": mustMaterialSVG(
		`<path fill="#EF5350" d="M19.4 13.5l1.6-1.5-1.6-1.5.4-2.2-2.1-.6-.6-2.1-2.2.4L13.4 4.4 12 6l-1.4-1.6-1.5 1.6-2.2-.4-.6 2.1-2.1.6.4 2.2L3 12l1.6 1.5-.4 2.2 2.1.6.6 2.1 2.2-.4 1.5 1.6L12 18l1.4 1.6 1.5-1.6 2.2.4.6-2.1 2.1-.6-.4-2.2z"/>` +
			`<circle cx="12" cy="12" r="3.2" fill="#FFEBEE"/>`,
	),

	// npm / package.json (#CB3837)
	"file-npm": mustMaterialSVG(
		`<rect x="2.5" y="2.5" width="19" height="19" rx="2.2" fill="#CB3837"/>` +
			`<path fill="#FFFFFF" d="M6 6h12v12h-3V9h-3v9H6V6z"/>`,
	),

	// Git (.gitignore / .gitattributes) (#F05032)
	"file-git": mustMaterialSVG(
		`<polygon points="12,2.2 21.8,12 12,21.8 2.2,12" fill="#F05032"/>` +
			`<circle cx="10.2" cy="9.8" r="1.6" fill="#FFFFFF"/>` +
			`<circle cx="14.8" cy="12" r="1.6" fill="#FFFFFF"/>` +
			`<circle cx="10.2" cy="15.2" r="1.6" fill="#FFFFFF"/>` +
			`<path stroke="#FFFFFF" stroke-width="1.6" d="M8.5 7.5l1.7 2.3v5.4M10.2 9.8l4.6 2.2"/>`,
	),

	// LICENSE (#FFCA28 certificate/ribbon)
	"file-license": mustMaterialSVG(
		`<circle cx="12" cy="9.5" r="5.5" fill="#FFCA28"/>` +
			`<circle cx="12" cy="9.5" r="3" fill="#FFF8E1"/>` +
			`<polygon points="8.5,14 10.5,21.5 12,19 13.5,21.5 15.5,14" fill="#FFA000"/>`,
	),

	// Archive (.zip / .tar / .gz) (#FFB300)
	"file-archive": mustMaterialSVG(
		`<rect x="3" y="4" width="18" height="16" rx="2.2" fill="#FFB300"/>` +
			`<rect x="10.5" y="4" width="3" height="16" fill="#FFF8E1" fill-opacity="0.75"/>` +
			`<rect x="10.5" y="6" width="1.5" height="2" fill="#6D4C41"/>` +
			`<rect x="12" y="8" width="1.5" height="2" fill="#6D4C41"/>` +
			`<rect x="10.5" y="10" width="1.5" height="2" fill="#6D4C41"/>` +
			`<rect x="12" y="12" width="1.5" height="2" fill="#6D4C41"/>` +
			`<rect x="10" y="14.5" width="4" height="3.2" rx="0.8" fill="#5D4037"/>`,
	),

	// Binary / Executable (#7E57C2)
	"file-binary": mustMaterialSVG(
		`<rect x="5" y="5" width="14" height="14" rx="2.2" fill="#7E57C2"/>` +
			`<rect x="8.5" y="8.5" width="7" height="7" rx="1" fill="#EDE7F6"/>` +
			`<path stroke="#7E57C2" stroke-width="1.8" stroke-linecap="round" d="M9 2.5V5M15 2.5V5M9 19v2.5M15 19v2.5M2.5 9H5M2.5 15H5M19 9h2.5M19 15h2.5"/>`,
	),

	// Default generic file (#90A4AE)
	"file-default": mustMaterialSVG(
		`<path fill="#90A4AE" d="M14 2H6c-1.1 0-2 .9-2 2v16c0 1.1.9 2 2 2h12c1.1 0 2-.9 2-2V8l-6-6z"/>` +
			`<path fill="#CFD8DC" d="M14 2v6h6l-6-6z"/>`,
	),
}

// ResolveMaterialIconKey resolves a file or folder name to its Material Icon Theme key.
func ResolveMaterialIconKey(name string, isDir, expanded bool) string {
	base := strings.ToLower(strings.TrimSpace(filepath.Base(name)))
	if isDir {
		key := resolveMaterialFolderBase(base)
		if expanded {
			return key + "-open"
		}
		return key
	}
	return resolveMaterialFileKey(base)
}

func resolveMaterialFolderBase(lowerName string) string {
	switch lowerName {
	case "src", "source", "sources":
		return "folder-src"
	case "cmd", "commands":
		return "folder-cmd"
	case "internal", "pkg", "lib", "libs", "packages", "core":
		return "folder-pkg"
	case "docs", "doc", "documentation":
		return "folder-docs"
	case "test", "tests", "__tests__", "spec", "specs", "e2e", "testdata":
		return "folder-test"
	case "assets", "images", "img", "static", "media", "public", "icons", "fonts":
		return "folder-assets"
	case "config", "configs", ".config", "settings", "conf":
		return "folder-config"
	case "build", "dist", "out", "target", "bin", "release", "output":
		return "folder-dist"
	case "scripts", "tools", "hack", "ci":
		return "folder-scripts"
	case "adapters", "plugins", "extensions", "middleware":
		return "folder-adapters"
	case "components", "ui", "views", "cds", "pages", "layouts", "widgets", "styles":
		return "folder-ui"
	case "third_party", "vendor", "deps", "external":
		return "folder-vendor"
	case "node_modules":
		return "folder-node"
	case ".git":
		return "folder-git"
	case ".github":
		return "folder-github"
	case ".vscode", ".idea":
		return "folder-vscode"
	default:
		return "folder"
	}
}

func resolveMaterialFileKey(lowerName string) string {
	// Exact filename matches first.
	switch lowerName {
	case "go.mod", "go.sum", "go.work", "go.work.sum":
		return "file-go-mod"
	case "package.json", "package-lock.json", "pnpm-lock.yaml", "yarn.lock", ".npmrc", ".nvmrc":
		return "file-npm"
	case "dockerfile", "containerfile", "docker-compose.yml", "docker-compose.yaml", "compose.yml", "compose.yaml", ".dockerignore":
		return "file-docker"
	case "makefile", "gnumakefile", "cmakelists.txt", "taskfile.yml", "taskfile.yaml", "justfile":
		return "file-makefile"
	case ".gitignore", ".gitattributes", ".gitmodules", ".gitkeep":
		return "file-git"
	case "license", "copying", "notice":
		return "file-license"
	case "gemfile", "rakefile":
		return "file-ruby"
	case ".env":
		return "file-env"
	case ".editorconfig", ".prettierrc", ".eslintrc":
		return "file-config"
	}

	// Prefix matches.
	if strings.HasPrefix(lowerName, ".env.") {
		return "file-env"
	}
	if strings.HasPrefix(lowerName, "license.") || strings.HasPrefix(lowerName, "license-") {
		return "file-license"
	}
	if strings.HasPrefix(lowerName, "dockerfile.") || strings.HasSuffix(lowerName, ".dockerfile") {
		return "file-docker"
	}

	// Extension matches.
	switch strings.ToLower(filepath.Ext(lowerName)) {
	case ".go":
		return "file-go"
	case ".ts", ".mts", ".cts":
		return "file-ts"
	case ".tsx", ".jsx":
		return "file-react"
	case ".js", ".mjs", ".cjs":
		return "file-js"
	case ".py", ".pyw", ".pyi":
		return "file-py"
	case ".rs":
		return "file-rust"
	case ".c", ".h":
		return "file-c"
	case ".cpp", ".cc", ".cxx", ".hpp", ".hh", ".hxx":
		return "file-cpp"
	case ".java", ".jar", ".class":
		return "file-java"
	case ".rb", ".erb":
		return "file-ruby"
	case ".php":
		return "file-php"
	case ".swift":
		return "file-swift"
	case ".kt", ".kts":
		return "file-kotlin"
	case ".zig":
		return "file-zig"
	case ".lua":
		return "file-lua"
	case ".dart":
		return "file-dart"
	case ".html", ".htm":
		return "file-html"
	case ".css":
		return "file-css"
	case ".scss", ".sass", ".less":
		return "file-scss"
	case ".vue":
		return "file-vue"
	case ".svelte":
		return "file-svelte"
	case ".json", ".jsonc", ".json5":
		return "file-json"
	case ".yaml", ".yml":
		return "file-yaml"
	case ".toml":
		return "file-toml"
	case ".xml", ".plist", ".xhtml":
		return "file-xml"
	case ".ini", ".conf", ".cfg", ".properties":
		return "file-config"
	case ".sql", ".db", ".sqlite", ".sqlite3":
		return "file-sql"
	case ".md", ".mdx", ".markdown":
		return "file-md"
	case ".txt", ".log", ".csv", ".tsv":
		return "file-txt"
	case ".pdf":
		return "file-pdf"
	case ".svg":
		return "file-svg"
	case ".png", ".jpg", ".jpeg", ".gif", ".webp", ".ico", ".bmp", ".avif":
		return "file-image"
	case ".mp3", ".wav", ".ogg", ".flac", ".mp4", ".mov", ".webm", ".mkv":
		return "file-media"
	case ".sh", ".bash", ".zsh", ".fish":
		return "file-shell"
	case ".ps1", ".psm1", ".psd1", ".bat", ".cmd":
		return "file-powershell"
	case ".zip", ".tar", ".gz", ".tgz", ".7z", ".rar", ".bz2", ".xz":
		return "file-archive"
	case ".exe", ".dll", ".so", ".dylib", ".wasm", ".bin", ".o", ".a":
		return "file-binary"
	default:
		return "file-default"
	}
}

// MaterialIcon returns the pre-parsed multi-color *ui.SVG for key, or nil if unknown.
func MaterialIcon(key string) *ui.SVG {
	return materialIconRegistry[key]
}

// MaterialIconKeys returns the sorted list of all registered Material Icon Theme keys.
func MaterialIconKeys() []string {
	keys := make([]string, 0, len(materialIconRegistry))
	for k := range materialIconRegistry {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	return keys
}

// FileTreeIcon renders a full multi-color Material Icon Theme SVG for a file or
// folder entry using MyGo's native cached SVG image pipeline (ui.Image).
func FileTreeIcon(c *ui.Context, _ Palette, name string, isDir, expanded bool, size float32) ui.Element {
	if size <= 0 {
		size = IconSizeMD
	}
	key := ResolveMaterialIconKey(name, isDir, expanded)
	svg := materialIconRegistry[key]
	if svg == nil {
		if isDir {
			svg = materialIconRegistry["folder"]
		} else {
			svg = materialIconRegistry["file-default"]
		}
	}
	return ui.Image(c, svg).Size(size, size).Shrink(0)
}
