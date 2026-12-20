package acphost

import (
	_ "embed"
	"encoding/json"
	"fmt"
	"strings"
)

// engines_manifest.json is the single declarative source of truth for the
// built-in engines: discovery candidates, install packages, allowlists,
// terminal-CLI effort levels, resume flags and aliases. Adding or updating an
// engine is a one-place edit of that file.
//
//go:embed engines_manifest.json
var enginesManifestJSON []byte

type manifestCandidate struct {
	Name string   `json:"name"`
	Args []string `json:"args"`
}

type manifestPackage struct {
	Name    string   `json:"name"`
	Bin     string   `json:"bin"`
	ACPArgs []string `json:"acpArgs"`
}

type manifestResume struct {
	Last          []string `json:"last"`
	Session       []string `json:"session"` // "{id}" is substituted with the session id
	SessionAsTail bool     `json:"sessionAsTail"`
}

type manifestEngine struct {
	ID                      string              `json:"id"`
	Label                   string              `json:"label"`
	CatalogProtocol         string              `json:"catalogProtocol"`
	InstallHint             string              `json:"installHint"`
	ChatUIUnsupportedReason string              `json:"chatUIUnsupportedReason"`
	Aliases                 []string            `json:"aliases"`
	ACP                     []manifestCandidate `json:"acp"`
	TUI                     []string            `json:"tui"`
	CLIPackage              *manifestPackage    `json:"cliPackage,omitempty"`
	AdapterPackage          *manifestPackage    `json:"adapterPackage,omitempty"`
	Packages                []manifestPackage   `json:"packages"`
	Efforts                 []string            `json:"efforts"`
	Resume                  manifestResume      `json:"resume"`
	EffortFlag              string              `json:"effortFlag"`
	PromptFlag              string              `json:"promptFlag"`
}

var builtinManifest = mustLoadManifest(enginesManifestJSON)

func mustLoadManifest(data []byte) []manifestEngine {
	var engines []manifestEngine
	if err := json.Unmarshal(data, &engines); err != nil {
		panic(fmt.Sprintf("acphost: invalid engines_manifest.json: %v", err))
	}
	return engines
}

func manifestEngineByID(id string) (manifestEngine, bool) {
	for _, e := range builtinManifest {
		if e.ID == id {
			return e, true
		}
	}
	return manifestEngine{}, false
}

var builtinEngineSpecs = buildEngineSpecs(builtinManifest)

// Only these engine IDs can cause an npm/bun installation. Package names are
// never accepted from the renderer or interpolated into a shell command.
// For builtin-ACP engines this is the unified cliPackage; for adapter-mode
// engines this is the primary adapterPackage (while engineInstallPackagesFor
// returns the full set of missing CLI + adapter packages to install).
var engineInstallPackages = manifestMap(func(e manifestEngine, out map[string]string) {
	if e.AdapterPackage != nil && e.AdapterPackage.Name != "" {
		out[e.ID] = e.AdapterPackage.Name
		return
	}
	if e.CLIPackage != nil && e.CLIPackage.Name != "" {
		out[e.ID] = e.CLIPackage.Name
		return
	}
	if len(e.Packages) > 0 {
		out[e.ID] = e.Packages[0].Name
	}
})

var engineCLIPackages = manifestMap(func(e manifestEngine, out map[string]string) {
	if e.CLIPackage != nil && e.CLIPackage.Name != "" {
		out[e.ID] = e.CLIPackage.Name
	}
})

var engineAdapterPackages = manifestMap(func(e manifestEngine, out map[string]string) {
	if e.AdapterPackage != nil && e.AdapterPackage.Name != "" {
		out[e.ID] = e.AdapterPackage.Name
	}
})

// engineDefaultInstallPackages returns all packages required to install a
// missing engine from scratch (CLI + adapter for adapter-mode engines, or the
// unified CLI package for builtin-ACP engines).
func engineDefaultInstallPackages(engineID string) []string {
	e, ok := manifestEngineByID(engineID)
	if !ok {
		return nil
	}
	var pkgs []string
	if e.CLIPackage != nil && e.CLIPackage.Name != "" {
		pkgs = append(pkgs, e.CLIPackage.Name)
	}
	if e.AdapterPackage != nil && e.AdapterPackage.Name != "" && e.AdapterPackage.Name != engineCLIPackages[engineID] {
		pkgs = append(pkgs, e.AdapterPackage.Name)
	}
	if len(pkgs) == 0 && len(e.Packages) > 0 && e.Packages[0].Name != "" {
		pkgs = append(pkgs, e.Packages[0].Name)
	}
	return pkgs
}

// engineMissingInstallPackages computes the exact missing layer package(s) to
// install for entry:
//   - Missing: CLI + adapter (or unified CLI package for builtin-ACP engines)
//   - AdapterOnly: missing CLI package (e.g. @anthropic-ai/claude-code, @github/copilot)
//   - CLIOnly: missing ACP adapter package (or unified package if builtin)
//   - Ready: none
func engineMissingInstallPackages(entry EngineInfo) []string {
	if entry.Custom {
		return nil
	}
	e, ok := manifestEngineByID(entry.ID)
	if !ok {
		return nil
	}
	state := entry.LayerState()
	if state == EngineLayerReady {
		return nil
	}
	cliPkg := ""
	if e.CLIPackage != nil {
		cliPkg = strings.TrimSpace(e.CLIPackage.Name)
	}
	adapterPkg := ""
	if e.AdapterPackage != nil {
		adapterPkg = strings.TrimSpace(e.AdapterPackage.Name)
	}
	switch state {
	case EngineLayerAdapterOnly:
		if cliPkg != "" {
			return []string{cliPkg}
		}
		return nil
	case EngineLayerCLIOnly:
		if adapterPkg != "" {
			return []string{adapterPkg}
		}
		if cliPkg != "" {
			return []string{cliPkg}
		}
		return nil
	default: // EngineLayerMissing
		return engineDefaultInstallPackages(entry.ID)
	}
}

func appendUniquePackage(list []manifestPackage, pkg manifestPackage) []manifestPackage {
	if strings.TrimSpace(pkg.Name) == "" {
		return list
	}
	for _, existing := range list {
		if existing.Name == pkg.Name {
			return list
		}
	}
	return append(list, pkg)
}

func manifestAllPackages(e manifestEngine) []manifestPackage {
	var all []manifestPackage
	if e.CLIPackage != nil {
		all = appendUniquePackage(all, *e.CLIPackage)
	}
	if e.AdapterPackage != nil {
		all = appendUniquePackage(all, *e.AdapterPackage)
	}
	for _, p := range e.Packages {
		all = appendUniquePackage(all, p)
	}
	return all
}

// All allowlisted npm/bun packages that can back an installed ACP engine or its Agent CLI.
var engineAllowedPackages = func() map[string][]string {
	out := map[string][]string{}
	for _, e := range builtinManifest {
		for _, p := range manifestAllPackages(e) {
			out[e.ID] = append(out[e.ID], p.Name)
		}
	}
	return out
}()

// Binary names exposed by each allowlisted npm/bun package.
var packageExecutableNames = func() map[string]string {
	out := map[string]string{}
	for _, e := range builtinManifest {
		for _, p := range manifestAllPackages(e) {
			if p.Bin != "" {
				out[p.Name] = p.Bin
			}
		}
	}
	return out
}()

var packageACPArgs = func() map[string][]string {
	out := map[string][]string{}
	for _, e := range builtinManifest {
		for _, p := range manifestAllPackages(e) {
			if len(p.ACPArgs) > 0 {
				out[p.Name] = append([]string(nil), p.ACPArgs...)
			}
		}
	}
	return out
}()

// manifestVersionCheckCLIs contains every built-in Agent CLI binary from the
// manifest (never stdin-blocking standalone ACP adapter servers).
var manifestVersionCheckCLIs = func() map[string]bool {
	out := map[string]bool{}
	for _, e := range builtinManifest {
		for _, name := range e.TUI {
			if n := strings.ToLower(strings.TrimSpace(name)); n != "" {
				out[n] = true
			}
		}
		if e.CLIPackage != nil {
			if n := strings.ToLower(strings.TrimSpace(e.CLIPackage.Bin)); n != "" {
				out[n] = true
			}
		}
	}
	return out
}()

// manifestStdinOnlyAdapters contains standalone stdio ACP adapters that block
// waiting for JSON-RPC on stdin if invoked with --version.
var manifestStdinOnlyAdapters = func() map[string]bool {
	out := map[string]bool{
		"claude-agent-acp":        true,
		"claude-code-acp":         true,
		"codex-acp":               true,
		"pi-acp":                  true,
		"copilot-language-server": true,
		"npx":                     true,
	}
	for _, e := range builtinManifest {
		if e.AdapterPackage != nil {
			if n := strings.ToLower(strings.TrimSpace(e.AdapterPackage.Bin)); n != "" {
				out[n] = true
			}
		}
	}
	return out
}()

func manifestMap(fill func(manifestEngine, map[string]string)) map[string]string {
	out := map[string]string{}
	for _, e := range builtinManifest {
		fill(e, out)
	}
	return out
}

func buildEngineSpecs(engines []manifestEngine) []builtinEngineSpec {
	specs := make([]builtinEngineSpec, 0, len(engines))
	for _, e := range engines {
		spec := builtinEngineSpec{
			catalogProtocol:         e.CatalogProtocol,
			id:                      e.ID,
			label:                   e.Label,
			installHint:             e.InstallHint,
			chatUIUnsupportedReason: e.ChatUIUnsupportedReason,
		}
		for _, c := range e.ACP {
			spec.candidates = append(spec.candidates, agentCandidate{name: c.Name, args: c.Args})
		}
		for _, name := range e.TUI {
			spec.tuiCandidates = append(spec.tuiCandidates, agentCandidate{name: name})
		}
		specs = append(specs, spec)
	}
	return specs
}

// canonicalEngineID maps CLI binary names and aliases onto built-in engine IDs.
func canonicalEngineID(id string) string {
	normalized := strings.ToLower(strings.TrimSpace(id))
	for _, e := range builtinManifest {
		if e.ID == normalized {
			return e.ID
		}
		for _, alias := range e.Aliases {
			if alias == normalized {
				return e.ID
			}
		}
	}
	return normalized
}

// SupportedCLIEfforts returns the canonical effort values verified to be
// accepted by the given engine's terminal CLI. Unknown or non-effort CLIs
// return nil so the launcher never fabricates unsupported flags.
func SupportedCLIEfforts(engineID string) []string {
	e, ok := manifestEngineByID(canonicalEngineID(engineID))
	if !ok || len(e.Efforts) == 0 {
		return nil
	}
	return append([]string(nil), e.Efforts...)
}

// SupportsCLIResume reports whether the built-in terminal CLI for engineID has
// a verified flag or subcommand to resume an existing session.
func SupportsCLIResume(engineID string) bool {
	e, ok := manifestEngineByID(canonicalEngineID(engineID))
	return ok && len(e.Resume.Last) > 0
}

func appendCLIResumeLeadArgs(engine, sessionID string, args []string) []string {
	e, ok := manifestEngineByID(engine)
	if !ok {
		return args
	}
	if sessionID == "" {
		return append(args, e.Resume.Last...)
	}
	for _, a := range e.Resume.Session {
		args = append(args, strings.ReplaceAll(a, "{id}", sessionID))
	}
	return args
}

func manifestEffortFlag(engine string) string {
	e, _ := manifestEngineByID(engine)
	return e.EffortFlag
}

func manifestPromptFlag(engine string) string {
	e, _ := manifestEngineByID(engine)
	return e.PromptFlag
}
