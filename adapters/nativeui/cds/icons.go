package cds

import (
	"slices"

	"github.com/egoist/mygo/ui"
)

const svgOpen = `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24" width="24" height="24" fill="none" stroke="currentColor" stroke-width="1.5" stroke-linecap="round" stroke-linejoin="round">`
const svgClose = `</svg>`

func mustIcon(body string) *ui.SVG {
	return ui.MustParseSVG([]byte(svgOpen + body + svgClose))
}

// iconRegistry holds the embedded CDS vector icon set parsed once at init.
var iconRegistry = map[string]*ui.SVG{
	"minimize": mustIcon(`<line x1="5" y1="12" x2="19" y2="12"/>`),
	"maximize": mustIcon(`<rect x="5" y="5" width="14" height="14" rx="1"/>`),
	"restore":  mustIcon(`<rect x="4" y="8" width="12" height="12" rx="1"/><path d="M8 8V4h12v12h-4"/>`),
	"quote":    mustIcon(`<path d="M10 6H5v6h4c0 3-1.5 4.8-4 5.8M20 6h-5v6h4c0 3-1.5 4.8-4 5.8"/>`),
	"copy":     mustIcon(`<rect x="8" y="8" width="12" height="12" rx="2"/><path d="M16 8V4H4v12h4"/>`),
	"undo":     mustIcon(`<path d="M9 14 4 9l5-5"/><path d="M4 9h10a6 6 0 0 1 0 12h-3"/>`),
	"power":    mustIcon(`<path d="M12 2v10"/><path d="M6.4 5.4a9 9 0 1 0 11.2 0"/>`),
	"sliders":  mustIcon(`<line x1="4" y1="7" x2="20" y2="7"/><circle cx="9" cy="7" r="2"/><line x1="4" y1="17" x2="20" y2="17"/><circle cx="15" cy="17" r="2"/>`),
	"eye":      mustIcon(`<path d="M2 12s3.5-7 10-7 10 7 10 7-3.5 7-10 7S2 12 2 12z"/><circle cx="12" cy="12" r="3"/>`),
	"eye-off":  mustIcon(`<path d="M3 3l18 18M10.6 5.1A11 11 0 0 1 12 5c6.5 0 10 7 10 7a16 16 0 0 1-3 3.8M6.3 6.3A16 16 0 0 0 2 12s3.5 7 10 7a10 10 0 0 0 4.2-.9M9.9 9.9a3 3 0 0 0 4.2 4.2"/>`),

	"members":       mustIcon(`<circle cx="9" cy="8" r="3"/><path d="M3 20v-2a6 6 0 0 1 12 0v2M16 5a3 3 0 0 1 0 6m2 3a5 5 0 0 1 3 5"/>`),
	"mention":       mustIcon(`<circle cx="12" cy="12" r="4"/><path d="M16 8v6a2.5 2.5 0 0 0 5 0v-2a9 9 0 1 0-4 7.5"/>`),
	"unified":       mustIcon(`<rect x="3" y="4" width="18" height="16" rx="2"/><path d="M7 9h10M7 14h7"/>`),
	"split":          mustIcon(`<rect x="3" y="4" width="18" height="16" rx="2"/><path d="M12 4v16"/>`),
	"split-vertical": mustIcon(`<rect x="3" y="4" width="18" height="16" rx="2"/><path d="M3 12h18"/>`),
	"shield-check":   mustIcon(`<path d="M12 22s8-4 8-10V5l-8-3-8 3v7c0 6 8 10 8 10z"/><polyline points="9 12 11 14 15 10"/>`),
	"book-open":      mustIcon(`<path d="M2 3h6a4 4 0 0 1 4 4v14a3 3 0 0 0-3-3H2z"/><path d="M22 3h-6a4 4 0 0 0-4 4v14a3 3 0 0 1 3-3h7z"/>`),
	"sessions":       mustIcon(`<path d="M21 11.5a8.38 8.38 0 0 1-.9 3.8 8.5 8.5 0 0 1-7.6 4.7 8.38 8.38 0 0 1-3.8-.9L3 21l1.9-5.7a8.38 8.38 0 0 1-.9-3.8 8.5 8.5 0 0 1 4.7-7.6 8.38 8.38 0 0 1 3.8-.9h.5a8.48 8.48 0 0 1 8 8v.5z"/>`),
	"check-circle":   mustIcon(`<circle cx="12" cy="12" r="9"/><polyline points="8.5 12.5 10.8 14.8 15.5 9.5"/>`),
	"chat":          mustIcon(`<path d="M21 15a2 2 0 0 1-2 2H7l-4 4V5a2 2 0 0 1 2-2h14a2 2 0 0 1 2 2z"/>`),
	"tangbao":       mustIcon(`<path d="M16.36 8.65A6.5 6.5 0 1 0 4.5 13.5L3.5 16.5H8.5"/><path d="M15.5 20.5A5 5 0 1 1 19.7 18.2L20.5 20.5Z"/>`),
	"code":          mustIcon(`<polyline points="16 18 22 12 16 6"/><polyline points="8 6 2 12 8 18"/>`),
	"sidebar":       mustIcon(`<rect x="3" y="3" width="18" height="18" rx="2"/><line x1="9" y1="3" x2="9" y2="21"/>`),
	"search":        mustIcon(`<circle cx="11" cy="11" r="7"/><line x1="21" y1="21" x2="16.65" y2="16.65"/>`),
	"settings":      mustIcon(`<circle cx="12" cy="12" r="3"/><path d="M19.4 15a1.65 1.65 0 0 0 .33 1.82l.06.06a2 2 0 1 1-2.83 2.83l-.06-.06a1.65 1.65 0 0 0-1.82-.33 1.65 1.65 0 0 0-1 1.51V21a2 2 0 1 1-4 0v-.09a1.65 1.65 0 0 0-1-1.51 1.65 1.65 0 0 0-1.82.33l-.06.06a2 2 0 1 1-2.83-2.83l.06-.06a1.65 1.65 0 0 0 .33-1.82 1.65 1.65 0 0 0-1.51-1H3a2 2 0 1 1 0-4h.09a1.65 1.65 0 0 0 1.51-1 1.65 1.65 0 0 0-.33-1.82l-.06-.06a2 2 0 1 1 2.83-2.83l.06.06a1.65 1.65 0 0 0 1.82.33h.09a1.65 1.65 0 0 0 1-1.51V3a2 2 0 1 1 4 0v.09a1.65 1.65 0 0 0 1 1.51h.09a1.65 1.65 0 0 0 1.82-.33l.06-.06a2 2 0 1 1 2.83 2.83l-.06.06a1.65 1.65 0 0 0-.33 1.82v.09a1.65 1.65 0 0 0 1.51 1H21a2 2 0 1 1 0 4h-.09a1.65 1.65 0 0 0-1.51 1z"/>`),
	"plus":          mustIcon(`<line x1="12" y1="5" x2="12" y2="19"/><line x1="5" y1="12" x2="19" y2="12"/>`),
	"close":         mustIcon(`<line x1="18" y1="6" x2="6" y2="18"/><line x1="6" y1="6" x2="18" y2="18"/>`),
	"folder":        mustIcon(`<path d="M22 19a2 2 0 0 1-2 2H4a2 2 0 0 1-2-2V5a2 2 0 0 1 2-2h5l2 3h9a2 2 0 0 1 2 2z"/>`),
	"paperclip":     mustIcon(`<path d="M21 11.5l-8.5 8.5a5 5 0 0 1-7.1-7.1l9.2-9.2a3.3 3.3 0 0 1 4.7 4.7l-9.2 9.2a1.6 1.6 0 0 1-2.3-2.3l8.5-8.5"/>`),
	"file":          mustIcon(`<path d="M14 2H6a2 2 0 0 0-2 2v16a2 2 0 0 0 2 2h12a2 2 0 0 0 2-2V8z"/><polyline points="14 2 14 8 20 8"/>`),
	"diff":          mustIcon(`<line x1="12" y1="5" x2="12" y2="11"/><line x1="9" y1="8" x2="15" y2="8"/><line x1="9" y1="16" x2="15" y2="16"/><rect x="4" y="3" width="16" height="18" rx="2"/>`),
	"terminal":      mustIcon(`<polyline points="4 17 10 11 4 5"/><line x1="12" y1="19" x2="20" y2="19"/>`),
	"send":          mustIcon(`<line x1="12" y1="19" x2="12" y2="5"/><polyline points="5 12 12 5 19 12"/>`),
	"stop":          mustIcon(`<rect x="6" y="6" width="12" height="12" rx="2"/>`),
	"skip-forward":  mustIcon(`<polygon points="5 4 15 12 5 20 5 4"/><line x1="19" y1="5" x2="19" y2="19"/>`),
	"check":         mustIcon(`<polyline points="20 6 9 17 4 12"/>`),
	"x":             mustIcon(`<line x1="18" y1="6" x2="6" y2="18"/><line x1="6" y1="6" x2="18" y2="18"/>`),
	"warning":       mustIcon(`<path d="M10.29 3.86 1.82 18a2 2 0 0 0 1.71 3h16.94a2 2 0 0 0 1.71-3L13.71 3.86a2 2 0 0 0-3.42 0z"/><line x1="12" y1="9" x2="12" y2="13"/><line x1="12" y1="17" x2="12.01" y2="17"/>`),
	"chevron-down":  mustIcon(`<polyline points="6 9 12 15 18 9"/>`),
	"chevron-left":  mustIcon(`<polyline points="15 18 9 12 15 6"/>`),
	"chevron-right": mustIcon(`<polyline points="9 18 15 12 9 6"/>`),
	"chevron-up":    mustIcon(`<polyline points="18 15 12 9 6 15"/>`),
	"memory":        mustIcon(`<rect x="4" y="4" width="16" height="16" rx="2"/><rect x="9" y="9" width="6" height="6"/><line x1="9" y1="1" x2="9" y2="4"/><line x1="15" y1="1" x2="15" y2="4"/><line x1="9" y1="20" x2="9" y2="23"/><line x1="15" y1="20" x2="15" y2="23"/><line x1="20" y1="9" x2="23" y2="9"/><line x1="20" y1="14" x2="23" y2="14"/><line x1="1" y1="9" x2="4" y2="9"/><line x1="1" y1="14" x2="4" y2="14"/>`),
	"shield":        mustIcon(`<path d="M12 22s8-4 8-10V5l-8-3-8 3v7c0 6 8 10 8 10z"/>`),
	"shield-alert":  mustIcon(`<path d="M12 22s8-4 8-10V5l-8-3-8 3v7c0 6 8 10 8 10z"/><line x1="12" y1="8" x2="12" y2="12"/><line x1="12" y1="16" x2="12.01" y2="16"/>`),
	"shield-lock":   mustIcon(`<path d="M12 22s8-4 8-10V5l-8-3-8 3v7c0 6 8 10 8 10z"/><rect x="9.2" y="11" width="5.6" height="4.5" rx="1"/><path d="M10.4 11V9.7a1.6 1.6 0 0 1 3.2 0V11"/>`),
	"shield-off":    mustIcon(`<path d="M19.69 14a6.9 6.9 0 0 0 .31-2V5l-8-3-3.16 1.18"/><path d="M4.73 4.73 4 5v7c0 6 8 10 8 10a20.29 20.29 0 0 0 5.62-4.38"/><line x1="2" y1="2" x2="22" y2="22"/>`),
	"unfold":        mustIcon(`<polyline points="7 15 12 20 17 15"/><polyline points="7 9 12 4 17 9"/>`),
	"fold":          mustIcon(`<polyline points="7 20 12 15 17 20"/><polyline points="7 4 12 9 17 4"/>`),
	"lock":          mustIcon(`<rect x="5" y="11" width="14" height="10" rx="2"/><path d="M7 11V7a5 5 0 0 1 10 0v4"/>`),
	"shell-pwsh":       mustIcon(`<rect x="3" y="4" width="18" height="16" rx="2"/><polyline points="7 9 11 12 7 15"/><line x1="12" y1="15" x2="17" y2="15"/>`),
	"shell-powershell": mustIcon(`<path d="M5.5 4h14.5l-2 16H3.5z"/><polyline points="7.5 9.5 11.5 12 7.5 14.5"/><line x1="12.5" y1="15" x2="16" y2="15"/>`),
	"shell-cmd":        mustIcon(`<rect x="3" y="4" width="18" height="16" rx="2"/><path d="M9 10a2 2 0 1 0 0 4"/><line x1="12" y1="15" x2="16" y2="15"/>`),
	"shell-git-bash":   mustIcon(`<rect x="5" y="5" width="14" height="14" rx="2" transform="rotate(45 12 12)"/><circle cx="10" cy="10" r="1.2"/><circle cx="14.5" cy="12" r="1.2"/><circle cx="10" cy="15" r="1.2"/><path d="M10 11.2v2.6m0-3.8l3.5 1.7"/>`),
	"shell-bash":       mustIcon(`<rect x="3" y="4" width="18" height="16" rx="2"/><line x1="8.5" y1="9" x2="7.5" y2="15"/><line x1="11.5" y1="9" x2="10.5" y2="15"/><line x1="6.5" y1="11" x2="13" y2="11"/><line x1="6" y1="13.5" x2="12.5" y2="13.5"/><line x1="14.5" y1="15" x2="17.5" y2="15"/>`),
	"shell-zsh":        mustIcon(`<rect x="3" y="4" width="18" height="16" rx="2"/><path d="M7 9h4.5L7 15h4.5"/><line x1="17" y1="9" x2="13.5" y2="15"/>`),
	"shell-fish":       mustIcon(`<rect x="3" y="4" width="18" height="16" rx="2"/><path d="M6 12c2-2.6 4.5-3.4 7-2.6l3-2v9.2l-3-2c-2.5.8-5 0-7-2.6z"/>`),
	"shell-nu":         mustIcon(`<rect x="3" y="4" width="18" height="16" rx="2"/><polyline points="7 8.5 11.5 12 7 15.5"/><polyline points="12.5 8.5 17 12 12.5 15.5"/>`),
	"shell-msys2":      mustIcon(`<rect x="3" y="4" width="18" height="16" rx="2"/><polyline points="6.5 15.5 6.5 8.5 10 12.5 13.5 8.5 13.5 15.5"/><path d="M16 10h2v5.5"/>`),
	"shell-cygwin":     mustIcon(`<rect x="3" y="4" width="18" height="16" rx="2"/><path d="M15.5 9a4.2 4.2 0 1 0 0 6"/><polyline points="11 10 13.5 12 11 14"/>`),
	"shell-wsl":        mustIcon(`<rect x="3" y="4" width="18" height="16" rx="2"/><circle cx="10" cy="10" r="1.5"/><path d="M7.5 16c0-2 1.1-3.2 2.5-3.2s2.5 1.2 2.5 3.2"/><line x1="14" y1="15" x2="17.5" y2="15"/>`),
	"shell-custom":     mustIcon(`<rect x="3" y="4" width="18" height="16" rx="2"/><polyline points="7 9.5 10.5 12 7 14.5"/><line x1="11.5" y1="15" x2="15" y2="15"/><circle cx="17.5" cy="8.5" r="2"/>`),
	"branch":        mustIcon(`<line x1="6" y1="3" x2="6" y2="15"/><circle cx="18" cy="6" r="3"/><circle cx="6" cy="18" r="3"/><path d="M18 9a9 9 0 0 1-9 9"/>`),
	"fork":          mustIcon(`<circle cx="6" cy="6" r="3"/><circle cx="18" cy="6" r="3"/><circle cx="12" cy="18" r="3"/><path d="M6 9v1a2.5 2.5 0 0 0 2.5 2.5h7A2.5 2.5 0 0 0 18 10V9"/><line x1="12" y1="12.5" x2="12" y2="15"/>`),
	"trash":         mustIcon(`<polyline points="3 6 5 6 21 6"/><path d="M19 6l-1 14a2 2 0 0 1-2 2H8a2 2 0 0 1-2-2L5 6"/><path d="M10 11v6"/><path d="M14 11v6"/><path d="M9 6V4a1 1 0 0 1 1-1h4a1 1 0 0 1 1 1v2"/>`),
	"edit":          mustIcon(`<path d="M11 4H4a2 2 0 0 0-2 2v14a2 2 0 0 0 2 2h14a2 2 0 0 0 2-2v-7"/><path d="M18.5 2.5a2.12 2.12 0 0 1 3 3L12 15l-4 1 1-4 9.5-9.5z"/>`),
	"refresh":       mustIcon(`<path d="M18.75 12a6.75 6.75 0 1 1-1.98-4.77L18.5 9"/><path d="M18.5 5.5V9H15"/>`),
	"download":      mustIcon(`<path d="M21 15v4a2 2 0 0 1-2 2H5a2 2 0 0 1-2-2v-4"/><polyline points="7 10 12 15 17 10"/><line x1="12" y1="15" x2="12" y2="3"/>`),
	"external":      mustIcon(`<path d="M18 13v6a2 2 0 0 1-2 2H5a2 2 0 0 1-2-2V8a2 2 0 0 1 2-2h6"/><polyline points="15 3 21 3 21 9"/><line x1="10" y1="14" x2="21" y2="3"/>`),
	"model":         mustIcon(`<path d="M12 2 2 7l10 5 10-5-10-5z"/><polyline points="2 17 12 22 22 17"/><polyline points="2 12 12 17 22 12"/>`),
	"engine":        mustIcon(`<rect x="5" y="5" width="14" height="14" rx="3"/><path d="M9 9h6v6H9z"/><line x1="12" y1="2" x2="12" y2="5"/><line x1="12" y1="19" x2="12" y2="22"/><line x1="2" y1="12" x2="5" y2="12"/><line x1="19" y1="12" x2="22" y2="12"/>`),
	"context":       mustIcon(`<circle cx="12" cy="12" r="9"/><path d="M12 3a9 9 0 0 1 9 9h-9V3z"/>`),
	"fingerprint":   mustIcon(`<path d="M4.5 11.5a7.5 7.5 0 0 1 13.2-4.8"/><path d="M19.3 9.5c.13.65.2 1.32.2 2 0 2.7-.45 5.3-1.35 7.7"/><path d="M4.5 14.5c-.15 1.5-.5 3-1.05 4.4"/><path d="M8.25 11.5a3.75 3.75 0 0 1 7.5 0c0 2.9-.55 5.7-1.6 8.3"/><path d="M8.25 11.5c0 2.5-.5 4.9-1.45 7.1"/><path d="M12 11.5c0 3-.55 5.9-1.6 8.5"/>`),
	"heart":         mustIcon(`<path d="M19 14c1.49-1.46 3-3.21 3-5.5A5.5 5.5 0 0 0 16.5 3c-1.76 0-3 .5-4.5 2-1.5-1.5-2.74-2-4.5-2A5.5 5.5 0 0 0 2 8.5c0 2.3 1.5 4.05 3 5.5l7 7Z"/>`),
	"globe":         mustIcon(`<circle cx="12" cy="12" r="9"/><line x1="3" y1="12" x2="21" y2="12"/><path d="M12 3a14.5 14.5 0 0 0 0 18 14.5 14.5 0 0 0 0-18"/>`),
	"help":          mustIcon(`<circle cx="12" cy="12" r="9"/><path d="M9.09 9a3 3 0 0 1 5.83 1c0 2-3 3-3 3"/><line x1="12" y1="17" x2="12.01" y2="17"/>`),
	"info":          mustIcon(`<circle cx="12" cy="12" r="9"/><line x1="12" y1="16" x2="12" y2="12"/><line x1="12" y1="8" x2="12.01" y2="8"/>`),
	"save":          mustIcon(`<path d="M19 21H5a2 2 0 0 1-2-2V5a2 2 0 0 1 2-2h11l5 5v11a2 2 0 0 1-2 2z"/><polyline points="17 21 17 13 7 13 7 21"/><polyline points="7 3 7 8 15 8"/>`),
	"upload":        mustIcon(`<path d="M21 15v4a2 2 0 0 1-2 2H5a2 2 0 0 1-2-2v-4"/><polyline points="17 8 12 3 7 8"/><line x1="12" y1="3" x2="12" y2="15"/>`),
	"logout":        mustIcon(`<path d="M9 21H5a2 2 0 0 1-2-2V5a2 2 0 0 1 2-2h4"/><polyline points="16 17 21 12 16 7"/><line x1="21" y1="12" x2="9" y2="12"/>`),
	"login":         mustIcon(`<path d="M15 3h4a2 2 0 0 1 2 2v14a2 2 0 0 1-2 2h-4"/><polyline points="10 17 15 12 10 7"/><line x1="15" y1="12" x2="3" y2="12"/>`),
	"star":          mustIcon(`<polygon points="12 2 15.09 8.26 22 9.27 17 14.14 18.18 21.02 12 17.77 5.82 21.02 7 14.14 2 9.27 8.91 8.26 12 2"/>`),
	"folder-open":   mustIcon(`<path d="M5 19a2 2 0 0 1-2-2V5a2 2 0 0 1 2-2h4l2 3h9a2 2 0 0 1 2 2v1"/><path d="M2 19l2.4-7.2A2 2 0 0 1 6.3 10.5H20a2 2 0 0 1 1.9 2.6L20 19Z"/>`),
	"database":      mustIcon(`<ellipse cx="12" cy="5" rx="9" ry="3"/><path d="M21 12c0 1.66-4 3-9 3s-9-1.34-9-3"/><path d="M3 5v14c0 1.66 4 3 9 3s9-1.34 9-3V5"/>`),
	"rotate-ccw":    mustIcon(`<path d="M5.25 12a6.75 6.75 0 1 0 1.98-4.77L5.5 9"/><path d="M5.5 5.5V9H9"/>`),
	"user-plus":     mustIcon(`<path d="M16 21v-2a4 4 0 0 0-4-4H5a4 4 0 0 0-4 4v2"/><circle cx="8.5" cy="7" r="4"/><line x1="20" y1="8" x2="20" y2="14"/><line x1="23" y1="11" x2="17" y2="11"/>`),
	"key":           mustIcon(`<path d="m21 2-2 2m-7.61 7.61a5.5 5.5 0 1 1-7.778 7.778 5.5 5.5 0 0 1 7.777-7.777zm0 0L15.5 7.5m0 0 3 3L22 7l-3-3m-3.5 3.5L19 4"/>`),
	"puzzle":        mustIcon(`<path d="M4.5 7h4.3a2.1 2.1 0 1 1 3.4 0h4.3a1 1 0 0 1 1 1v3.8a2.1 2.1 0 1 1 0 3.4V19a1 1 0 0 1-1 1h-12a1 1 0 0 1-1-1v-3.8a2.1 2.1 0 1 0 0-3.4V8a1 1 0 0 1 1-1z"/>`),
	"keyboard":      mustIcon(`<rect x="2" y="5" width="20" height="14" rx="2.5"/><line x1="6" y1="10" x2="6.01" y2="10"/><line x1="10" y1="10" x2="10.01" y2="10"/><line x1="14" y1="10" x2="14.01" y2="10"/><line x1="18" y1="10" x2="18.01" y2="10"/><line x1="7" y1="14.5" x2="17" y2="14.5"/>`),
}

// Icon returns the parsed inline *ui.SVG for name, or nil if unknown.
func Icon(name string) *ui.SVG {
	return iconRegistry[name]
}

// IconNames returns the sorted list of all embedded CDS icon names.
func IconNames() []string {
	names := make([]string, 0, len(iconRegistry))
	for name := range iconRegistry {
		names = append(names, name)
	}
	slices.Sort(names)
	return names
}

// IconView renders an inline SVG icon at size DIPs (default 16) tinted with color.
func IconView(c *ui.Context, name string, size float32, color ui.Color) ui.Element {
	if size <= 0 {
		size = IconSizeMD
	}
	e := ui.Icon(c, Icon(name)).Size(size, size).Shrink(0)
	if color.A > 0 {
		e.TextColor(color)
	}
	return e
}

// IconButton renders a 28x28 (SM/r8) vector icon button with tooltip and active styling.
func IconButton(c *ui.Context, pal Palette, name, tooltip string, active bool) ui.Element {
	return IconButtonSized(c, pal, name, tooltip, ButtonHeightSM, active)
}

// IconButtonSized renders a square vector icon button at size DIPs (default 28)
// with tooltip and active styling.
func IconButtonSized(c *ui.Context, pal Palette, name, tooltip string, size float32, active bool) ui.Element {
	if size <= 0 {
		size = ButtonHeightSM
	}
	radius := RadiusBtnSM
	iconSize := IconSizeMD
	switch {
	case size <= 20:
		radius = RadiusBtnXS
		iconSize = IconSizeXS
	case size <= ButtonHeightXS:
		radius = RadiusBtnXS
		iconSize = IconSizeSM
	case size <= ButtonHeightSM:
		radius = RadiusBtnSM
		iconSize = IconSizeSM
	case size >= ButtonHeightLG:
		radius = RadiusBtnLG
		iconSize = IconSizeLG
	}

	b := ui.ButtonBase(c).
		Size(size, size).
		Center().
		Radius(radius).
		Shrink(0).
		Checked(active)
	if tooltip != "" {
		b.Label(tooltip).Tooltip(tooltip)
	} else {
		b.Label(name)
	}

	hovered := b.Hovered() && !b.IsDisabled()
	pressed := b.Pressed() && !b.IsDisabled()

	bg := ui.Transparent
	border := ui.Transparent
	fg := pal.TextSecondary
	switch {
	case active:
		bg, border, fg = ActiveToggleColors(pal)
	case pressed:
		bg = pal.SurfacePressed
		fg = pal.TextPrimary
	case hovered:
		bg = pal.SurfaceHover
		fg = pal.TextPrimary
	}
	b.Background(bg).Border(1, border).Transition(ColorTransition(c))
	InteractiveCursor(b)
	b.FocusRing(true)
	b.Children(func() {
		wrap := ui.Box(c).Center().Children(func() {
			IconView(c, name, iconSize, fg)
		})
		ApplyPressVisual(c, wrap, pressed)
	})
	return b
}

// IconAction renders a square semantic SVG action button matching the CDS
// button variant/size ladder, carrying hover tooltip and accessibility label.
func IconAction(c *ui.Context, pal Palette, name, tooltip string, variant ButtonVariant, size ButtonSize) ui.Element {
	h, rad, _, _ := ButtonMetrics(size)
	iconSize := IconSizeMD
	switch size {
	case ButtonXS, ButtonSM:
		iconSize = IconSizeSM
	case ButtonLG:
		iconSize = IconSizeLG
	}
	b := ui.ButtonBase(c).
		Size(h, h).
		Radius(rad).
		Center().
		Shrink(0)
	if tooltip != "" {
		b.Label(tooltip).Tooltip(tooltip)
	} else {
		b.Label(name)
	}
	hovered := b.Hovered() && !b.IsDisabled()
	pressed := b.Pressed() && !b.IsDisabled()
	bg, border, fg := buttonStateColors(pal, variant, hovered, pressed)
	InteractiveCursor(b)
	b.Background(bg).Border(1, border).Transition(ColorTransition(c))
	if (variant == ButtonPrimary || variant == ButtonSecondary) && !b.IsDisabled() {
		b.Shadow(0, 1, 3, 0, pal.ShadowSM)
	}
	b.FocusRing(true)
	b.Children(func() {
		wrap := ui.Box(c).Center().Children(func() {
			IconView(c, name, iconSize, fg)
		})
		ApplyPressVisual(c, wrap, pressed)
	})
	return b
}

// IconButtonDanger renders a 28x28 vector icon button with danger hover/press styling.
func IconButtonDanger(c *ui.Context, pal Palette, name, tooltip string) ui.Element {
	size := ButtonHeightSM
	b := ui.ButtonBase(c).
		Size(size, size).
		Center().
		Radius(RadiusBtnSM).
		Shrink(0)
	if tooltip != "" {
		b.Label(tooltip).Tooltip(tooltip)
	} else {
		b.Label(name)
	}

	hovered := b.Hovered() && !b.IsDisabled()
	pressed := b.Pressed() && !b.IsDisabled()

	bg := ui.Transparent
	border := ui.Transparent
	fg := pal.TextSecondary
	switch {
	case pressed:
		bg = pal.DangerSubtle
		border = pal.Danger.Alpha(0.35)
		fg = pal.Danger
	case hovered:
		bg = pal.DangerSubtle
		fg = pal.Danger
	}
	b.Background(bg).Border(1, border).Transition(ColorTransition(c))
	InteractiveCursor(b)
	b.FocusRing(true)
	b.Children(func() {
		wrap := ui.Box(c).Center().Children(func() {
			IconView(c, name, IconSizeSM, fg)
		})
		ApplyPressVisual(c, wrap, pressed)
	})
	return b
}

// IconButtonRound renders a circular vector icon button with tooltip and shadow.
func IconButtonRound(c *ui.Context, pal Palette, name, tooltip string, size float32) ui.Element {
	if size <= 0 {
		size = 32
	}
	b := ui.ButtonBase(c).
		Size(size, size).
		Center().
		Radius(size / 2).
		Shrink(0)
	if tooltip != "" {
		b.Label(tooltip).Tooltip(tooltip)
	} else {
		b.Label(name)
	}

	hovered := b.Hovered() && !b.IsDisabled()
	pressed := b.Pressed() && !b.IsDisabled()

	bg := pal.Surface1
	fg := pal.TextSecondary
	switch {
	case pressed:
		bg = pal.SurfacePressed
		fg = pal.TextPrimary
	case hovered:
		bg = pal.Surface2
		fg = pal.TextPrimary
	}
	b.Background(bg).
		Border(1, pal.Border).
		Shadow(0, 4, 14, 0, pal.ShadowSM).
		Transition(ColorTransition(c))
	InteractiveCursor(b)
	b.FocusRing(true)
	b.Children(func() {
		wrap := ui.Box(c).Center().Children(func() {
			IconView(c, name, IconSizeMD, fg)
		})
		ApplyPressVisual(c, wrap, pressed)
	})
	return b
}
