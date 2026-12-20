//go:build !windows

package cds

func probeSystemTypography() fontProbeResult {
	return fontProbeResult{
		cjkFamilies:     append([]string(nil), preferredCJKSansFamilies...),
		cjkHasMedium:    true,
		cjkHasSemibold:  true,
		primaryCapRatio: 0.70,
	}
}
