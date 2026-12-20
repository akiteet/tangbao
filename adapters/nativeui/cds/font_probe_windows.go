//go:build windows

package cds

import (
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

type dwGUID struct {
	Data1 uint32
	Data2 uint16
	Data3 uint16
	Data4 [8]byte
}

type dwFontMetrics struct {
	designUnitsPerEm       uint16
	ascent                 uint16
	descent                uint16
	lineGap                int16
	capHeight              uint16
	xHeight                uint16
	underlinePosition      int16
	underlineThickness     uint16
	strikethroughPosition  int16
	strikethroughThickness uint16
}

var (
	dwIIDFactory = dwGUID{0xb859ee5a, 0xd838, 0x4b5b, [8]byte{0xa2, 0xe8, 0x1a, 0xdc, 0x7d, 0x93, 0xdb, 0x48}}
	dwDLL        = windows.NewLazySystemDLL("dwrite.dll")
	dwCreateFact = dwDLL.NewProc("DWriteCreateFactory")
)

const (
	dwComRelease                   = 2
	dwFactoryGetSystemCollection   = 3
	dwCollectionGetFontFamily      = 4
	dwCollectionFindFamilyName     = 5
	dwFamilyGetFirstMatchingFont   = 7
	dwFontGetWeight                = 4
	dwFontGetSimulations           = 10
	dwFontHasCharacter             = 12
	dwFontCreateFontFace           = 13
	dwFaceGetMetrics               = 8
	dwStretchNormal                = 5
	dwStyleNormal                  = 0
	dwFactoryTypeShared            = 0
	dwHanSampleRune                = 0x4E2D // '中'
	defaultPrimaryCapHeightRatio   = float32(0.70)
)

func dwPtr(p uintptr) unsafe.Pointer { return *(*unsafe.Pointer)(unsafe.Pointer(&p)) }

//go:uintptrescapes
func dwCall(obj uintptr, idx int, args ...uintptr) uintptr {
	vtbl := *(*uintptr)(dwPtr(obj))
	fn := *(*uintptr)(unsafe.Add(dwPtr(vtbl), idx*int(unsafe.Sizeof(uintptr(0)))))
	var a [8]uintptr
	a[0] = obj
	n := copy(a[1:], args)
	r, _, _ := syscall.SyscallN(fn, a[:n+1]...)
	return r
}

func dwFailed(hr uintptr) bool { return int32(uint32(hr)) < 0 }

func dwRelease(obj uintptr) {
	if obj != 0 {
		dwCall(obj, dwComRelease)
	}
}

func dwFindFamily(coll uintptr, name string) (uintptr, bool) {
	u16, err := syscall.UTF16FromString(name)
	if err != nil {
		return 0, false
	}
	var idx uint32
	var exists int32
	hr := dwCall(coll, dwCollectionFindFamilyName, uintptr(unsafe.Pointer(&u16[0])), uintptr(unsafe.Pointer(&idx)), uintptr(unsafe.Pointer(&exists)))
	if dwFailed(hr) || exists == 0 {
		return 0, false
	}
	var fam uintptr
	if dwFailed(dwCall(coll, dwCollectionGetFontFamily, uintptr(idx), uintptr(unsafe.Pointer(&fam)))) || fam == 0 {
		return 0, false
	}
	return fam, true
}

func dwMatchFont(fam uintptr, weight int) (actualWeight int, simulations uint32, hasHan bool, capRatio float32, ok bool) {
	var font uintptr
	hr := dwCall(fam, dwFamilyGetFirstMatchingFont, uintptr(weight), dwStretchNormal, dwStyleNormal, uintptr(unsafe.Pointer(&font)))
	if dwFailed(hr) || font == 0 {
		return 0, 0, false, 0, false
	}
	defer dwRelease(font)

	actualWeight = int(uint32(dwCall(font, dwFontGetWeight)))
	simulations = uint32(dwCall(font, dwFontGetSimulations))

	var han int32
	if !dwFailed(dwCall(font, dwFontHasCharacter, dwHanSampleRune, uintptr(unsafe.Pointer(&han)))) && han != 0 {
		hasHan = true
	}

	var face uintptr
	if !dwFailed(dwCall(font, dwFontCreateFontFace, uintptr(unsafe.Pointer(&face)))) && face != 0 {
		defer dwRelease(face)
		var m dwFontMetrics
		dwCall(face, dwFaceGetMetrics, uintptr(unsafe.Pointer(&m)))
		if m.designUnitsPerEm > 0 && m.capHeight > 0 {
			capRatio = float32(m.capHeight) / float32(m.designUnitsPerEm)
		}
	}
	return actualWeight, simulations, hasHan, capRatio, true
}

func probeSystemTypography() fontProbeResult {
	res := fontProbeResult{
		primaryCapRatio: defaultPrimaryCapHeightRatio,
	}
	if err := dwCreateFact.Find(); err != nil {
		return res
	}
	var factory uintptr
	hr, _, _ := dwCreateFact.Call(dwFactoryTypeShared, uintptr(unsafe.Pointer(&dwIIDFactory)), uintptr(unsafe.Pointer(&factory)))
	if dwFailed(hr) || factory == 0 {
		return res
	}
	defer dwRelease(factory)

	var coll uintptr
	if dwFailed(dwCall(factory, dwFactoryGetSystemCollection, uintptr(unsafe.Pointer(&coll)), 0)) || coll == 0 {
		return res
	}
	defer dwRelease(coll)

	// Measure exact cap-height ratio of the primary Latin UI font so optical
	// vertical centering adapts automatically across Windows 10 and 11.
	for _, latin := range []string{"Segoe UI Variable Text", "Segoe UI"} {
		if fam, ok := dwFindFamily(coll, latin); ok {
			_, _, _, ratio, matched := dwMatchFont(fam, WeightRegular)
			dwRelease(fam)
			if matched && ratio > 0.5 && ratio < 0.95 {
				res.primaryCapRatio = ratio
				break
			}
		}
	}

	// Probe candidate modern multi-weight Simplified Chinese sans-serif fonts.
	// Tier 1: real Regular (400) + real Semibold (500..650 when 600 requested) without faux bold.
	// Tier 2: real Regular (400) + real Medium (480..550 when 500 requested) without faux bold.
	// Partial single-weight installs (e.g. MiSans with only weight 330) are rejected.
	var tier1, tier2 []string
	for _, candidate := range preferredCJKSansFamilies {
		fam, ok := dwFindFamily(coll, candidate)
		if !ok {
			continue
		}
		w400, sim400, hasHan, _, ok400 := dwMatchFont(fam, WeightRegular)
		if !ok400 || !hasHan || sim400 != 0 || w400 < 380 || w400 > 420 {
			dwRelease(fam)
			continue
		}
		w600, sim600, _, _, ok600 := dwMatchFont(fam, WeightSemibold)
		if ok600 && sim600 == 0 && w600 >= 500 && w600 <= 650 {
			tier1 = append(tier1, candidate)
			dwRelease(fam)
			continue
		}
		w500, sim500, _, _, ok500 := dwMatchFont(fam, WeightMedium)
		if ok500 && sim500 == 0 && w500 >= 480 && w500 <= 550 {
			tier2 = append(tier2, candidate)
		}
		dwRelease(fam)
	}

	res.cjkFamilies = append(tier1, tier2...)
	res.cjkHasSemibold = len(tier1) > 0
	res.cjkHasMedium = len(tier1) > 0 || len(tier2) > 0
	return res
}
