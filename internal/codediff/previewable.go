package codediff

import (
	"bytes"
	"io"
	"os"
	"path/filepath"
	"strings"
	"unicode/utf8"
)

const previewSniffBytes = 4096

// knownUnpreviewableExts lists file extensions that cannot be meaningfully
// diff-previewed as UTF-8 text (images, media, archives, executables, compiled
// bytecode/objects, fonts, databases, binary office documents, and model blobs).
var knownUnpreviewableExts = map[string]bool{
	// Images & design
	".png": true, ".jpg": true, ".jpeg": true, ".gif": true, ".webp": true,
	".bmp": true, ".ico": true, ".icns": true, ".tif": true, ".tiff": true,
	".avif": true, ".heic": true, ".heif": true, ".psd": true, ".ai": true,
	".sketch": true, ".fig": true,
	// Audio & video
	".mp3": true, ".wav": true, ".ogg": true, ".flac": true, ".aac": true,
	".m4a": true, ".wma": true, ".opus": true, ".mp4": true, ".mov": true,
	".avi": true, ".mkv": true, ".webm": true, ".wmv": true, ".m4v": true,
	// Archives & packages
	".zip": true, ".tar": true, ".gz": true, ".tgz": true, ".bz2": true,
	".xz": true, ".7z": true, ".rar": true, ".zst": true, ".lz4": true,
	".whl": true, ".jar": true, ".war": true, ".ear": true, ".nupkg": true,
	".deb": true, ".rpm": true, ".dmg": true, ".iso": true, ".apk": true,
	".ipa": true, ".vsix": true, ".crx": true, ".msi": true, ".pkg": true,
	// Executables, libraries & compiled artifacts
	".exe": true, ".dll": true, ".so": true, ".dylib": true, ".a": true,
	".lib": true, ".o": true, ".obj": true, ".pdb": true, ".wasm": true,
	".class": true, ".pyc": true, ".pyo": true, ".pyd": true, ".beam": true,
	".rlib": true, ".node": true, ".sys": true, ".drv": true,
	// Binary office / document formats
	".pdf": true, ".doc": true, ".docx": true, ".xls": true, ".xlsx": true,
	".ppt": true, ".pptx": true, ".odt": true, ".ods": true, ".odp": true,
	".epub": true,
	// Fonts
	".ttf": true, ".otf": true, ".woff": true, ".woff2": true, ".eot": true,
	// Databases, serialized blobs & ML weights
	".db": true, ".sqlite": true, ".sqlite3": true, ".db-shm": true, ".db-wal": true,
	".mdb": true, ".parquet": true, ".arrow": true, ".feather": true,
	".pickle": true, ".pkl": true, ".npy": true, ".npz": true,
	".pt": true, ".pth": true, ".onnx": true, ".safetensors": true, ".gguf": true,
	".bin": true, ".dat": true, ".pak": true,
}

// IsKnownUnpreviewableExt reports whether relPath has an extension that is
// inherently binary / non-text-previewable in a code diff viewer.
func IsKnownUnpreviewableExt(relPath string) bool {
	ext := strings.ToLower(filepath.Ext(strings.TrimSpace(relPath)))
	return ext != "" && knownUnpreviewableExts[ext]
}

// IsUnpreviewableFile classifies whether relPath under root cannot be rendered
// as a text diff. It checks knownBinary, trailing directory paths, known binary
// extensions, and (when present on disk) a fast 4 KiB header sniff for NUL
// bytes or invalid UTF-8.
func IsUnpreviewableFile(root, relPath, status string, knownBinary bool) bool {
	if knownBinary {
		return true
	}
	norm := filepath.ToSlash(strings.TrimSpace(relPath))
	if norm == "" || strings.HasSuffix(norm, "/") {
		return true
	}
	if IsKnownUnpreviewableExt(norm) {
		return true
	}
	if strings.Contains(status, "D") || strings.TrimSpace(root) == "" {
		return false
	}

	full := filepath.Join(root, filepath.FromSlash(norm))
	info, err := os.Lstat(full)
	if err != nil {
		return false
	}
	if info.IsDir() {
		return true
	}
	if info.Mode()&os.ModeSymlink != 0 {
		// Symlinks can be previewed as git link target text.
		return false
	}
	if !info.Mode().IsRegular() {
		return true
	}
	if info.Size() == 0 {
		return false
	}

	f, err := os.Open(full)
	if err != nil {
		return true
	}
	defer f.Close()

	buf := make([]byte, previewSniffBytes)
	n, readErr := io.ReadFull(f, buf)
	if readErr != nil && readErr != io.EOF && readErr != io.ErrUnexpectedEOF {
		return true
	}
	sample := buf[:n]
	if len(sample) == 0 {
		return false
	}
	if bytes.IndexByte(sample, 0) >= 0 {
		return true
	}
	truncated := int64(n) < info.Size()
	if truncated {
		sample = trimIncompleteUTF8Tail(sample)
	}
	return !utf8.Valid(sample)
}

// trimIncompleteUTF8Tail strips up to 3 trailing bytes of a multi-byte UTF-8
// rune that was cut across a fixed-size read boundary so valid UTF-8 text files
// (such as CJK source files) are never misclassified as binary.
func trimIncompleteUTF8Tail(b []byte) []byte {
	n := len(b)
	if n == 0 {
		return b
	}
	for back := 1; back <= 3 && back <= n; back++ {
		c := b[n-back]
		if c < 0x80 {
			// Reached an ASCII byte; nothing trailing is an incomplete multi-byte rune.
			return b
		}
		if c&0xC0 == 0xC0 {
			// Found UTF-8 leading byte; check if its expected length exceeds remaining bytes.
			var need int
			switch {
			case c&0xE0 == 0xC0:
				need = 2
			case c&0xF0 == 0xE0:
				need = 3
			case c&0xF8 == 0xF0:
				need = 4
			default:
				return b
			}
			if back < need {
				return b[:n-back]
			}
			return b
		}
	}
	return b
}
