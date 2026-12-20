//go:build windows

package terminal

import (
	"strings"

	"golang.org/x/sys/windows/registry"
)

// detectWSLDistrosWindows reads registered WSL distributions from
// HKCU\Software\Microsoft\Windows\CurrentVersion\Lxss without spawning wsl.exe.
// This avoids slow cold-starts or interactive prompts when WSL has no distros.
func detectWSLDistrosWindows() []WSLDistro {
	baseKey, err := registry.OpenKey(registry.CURRENT_USER, `Software\Microsoft\Windows\CurrentVersion\Lxss`, registry.QUERY_VALUE|registry.ENUMERATE_SUB_KEYS)
	if err != nil {
		return nil
	}
	defer baseKey.Close()

	defaultGUID, _, _ := baseKey.GetStringValue("DefaultDistribution")
	subKeys, err := baseKey.ReadSubKeyNames(-1)
	if err != nil || len(subKeys) == 0 {
		return nil
	}

	var distros []WSLDistro
	for _, guid := range subKeys {
		k, err := registry.OpenKey(baseKey, guid, registry.QUERY_VALUE)
		if err != nil {
			continue
		}
		name, _, err := k.GetStringValue("DistributionName")
		state, _, stateErr := k.GetIntegerValue("State")
		osVer, _, _ := k.GetStringValue("OsVersion")
		k.Close()
		name = strings.TrimSpace(name)
		if err != nil || name == "" {
			continue
		}
		// State == 1 is Installed/Ready; skip installing/uninstalling placeholders.
		if stateErr == nil && state != 1 {
			continue
		}
		distros = append(distros, WSLDistro{
			Name:      name,
			Version:   strings.TrimSpace(osVer),
			IsDefault: defaultGUID != "" && strings.EqualFold(guid, defaultGUID),
		})
	}
	return distros
}
