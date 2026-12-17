package filescan

import (
	"bytes"
	"io"
	"path"
	"strings"
	"unicode"
)

// kind is what a file's first bytes say it is.
type kind string

const (
	kPDF    kind = "pdf"
	kZIP    kind = "zip"
	kOLE    kind = "ole" // legacy Office (.doc, .xls, .ppt)
	kPNG    kind = "png"
	kJPEG   kind = "jpeg"
	kGIF    kind = "gif"
	kWEBP   kind = "webp"
	kBMP    kind = "bmp"
	kTIFF   kind = "tiff"
	kGZIP   kind = "gzip"
	k7Z     kind = "7z"
	kRAR    kind = "rar"
	kRTF    kind = "rtf"
	kWASM   kind = "wasm"
	kText   kind = "text"
	kBinary kind = "binary" // not text, not recognised

	kExe    kind = "exe"    // Windows PE / DOS
	kELF    kind = "elf"    // Linux
	kMachO  kind = "macho"  // macOS (also Java classes share the fat magic)
	kScript kind = "script" // starts with #!
)

// headSize is how much of the start of a file is read to sniff it.
const headSize = 8 << 10

func readHead(r io.ReaderAt, size int64) []byte {
	n := int64(headSize)
	if size < n {
		n = size
	}
	buf := make([]byte, n)
	m, _ := r.ReadAt(buf, 0)
	return buf[:m]
}

func sniff(head []byte) kind {
	switch {
	case len(head) == 0:
		return kBinary
	case bytes.HasPrefix(head, []byte("MZ")) && bytes.IndexByte(head, 0) >= 0:
		return kExe
	case bytes.HasPrefix(head, []byte("\x7fELF")):
		return kELF
	case hasAnyPrefix(head, "\xfe\xed\xfa\xce", "\xce\xfa\xed\xfe", "\xfe\xed\xfa\xcf", "\xcf\xfa\xed\xfe", "\xca\xfe\xba\xbe"):
		return kMachO
	case bytes.HasPrefix(head, []byte("#!")):
		return kScript
	case bytes.HasPrefix(head, []byte("\x00asm")):
		return kWASM
	case bytes.HasPrefix(head, []byte("PK\x03\x04")), bytes.HasPrefix(head, []byte("PK\x05\x06")):
		return kZIP
	case bytes.HasPrefix(head, []byte("\xd0\xcf\x11\xe0\xa1\xb1\x1a\xe1")):
		return kOLE
	case bytes.Contains(head[:min(len(head), 1024)], []byte("%PDF-")):
		return kPDF
	case bytes.HasPrefix(head, []byte("\x89PNG\r\n\x1a\n")):
		return kPNG
	case bytes.HasPrefix(head, []byte("\xff\xd8\xff")):
		return kJPEG
	case bytes.HasPrefix(head, []byte("GIF87a")), bytes.HasPrefix(head, []byte("GIF89a")):
		return kGIF
	case len(head) >= 12 && bytes.HasPrefix(head, []byte("RIFF")) && bytes.Equal(head[8:12], []byte("WEBP")):
		return kWEBP
	case bytes.HasPrefix(head, []byte("BM")) && len(head) > 14 && bytes.IndexByte(head, 0) >= 0:
		return kBMP
	case bytes.HasPrefix(head, []byte("II*\x00")), bytes.HasPrefix(head, []byte("MM\x00*")):
		return kTIFF
	case bytes.HasPrefix(head, []byte("\x1f\x8b")):
		return kGZIP
	case bytes.HasPrefix(head, []byte("7z\xbc\xaf\x27\x1c")):
		return k7Z
	case bytes.HasPrefix(head, []byte("Rar!\x1a\x07")):
		return kRAR
	case bytes.HasPrefix(bytes.TrimLeft(head, " \t\r\n"), []byte("{\\rtf")):
		return kRTF
	}
	if isText(head) {
		return kText
	}
	return kBinary
}

func hasAnyPrefix(b []byte, prefixes ...string) bool {
	for _, p := range prefixes {
		if bytes.HasPrefix(b, []byte(p)) {
			return true
		}
	}
	return false
}

// isText: UTF-16 with a byte order mark, or bytes with no NUL and few control
// characters. Legacy 8-bit encodings (cp1251) pass.
func isText(head []byte) bool {
	if bytes.HasPrefix(head, []byte{0xff, 0xfe}) || bytes.HasPrefix(head, []byte{0xfe, 0xff}) {
		return true
	}
	if bytes.IndexByte(head, 0) >= 0 {
		return false
	}
	ctl := 0
	for _, b := range head {
		if b < 0x20 && b != '\t' && b != '\n' && b != '\r' && b != '\f' && b != 0x1b {
			ctl++
		}
	}
	return ctl*100 <= len(head) // at most 1%
}

// Extensions that run code, or open an installer, when a person opens them.
var executableExt = setOf(".exe", ".dll", ".scr", ".com", ".msi", ".msp", ".pif", ".cpl", ".sys", ".drv", ".ocx",
	".bat", ".cmd", ".ps1", ".psm1", ".vbs", ".vbe", ".wsf", ".wsh", ".hta", ".lnk", ".reg", ".jar", ".apk", ".app",
	".sh", ".bash", ".zsh", ".js", ".jse", ".mjs", ".command", ".run", ".bin", ".elf", ".so", ".dylib", ".dmg", ".iso", ".gadget")

func setOf(v ...string) map[string]bool {
	m := make(map[string]bool, len(v))
	for _, s := range v {
		m[s] = true
	}
	return m
}

// cleanExt is the file's last extension, lower case, with the tricks of
// trailing dots and spaces ("a.exe .") removed.
func cleanExt(name string) string {
	name = strings.TrimRight(strings.ToLower(name), ". \t")
	return path.Ext(name)
}

// suspiciousName finds names built to fool a person or a path handler:
// control characters, bidirectional overrides ("fdp.exe" shown as "exe.pdf"),
// path separators, or an absurd length.
func suspiciousName(name string) bool {
	if name == "" || len(name) > 255 {
		return true
	}
	for _, r := range name {
		if unicode.IsControl(r) {
			return true
		}
		switch r {
		case '\u202a', '\u202b', '\u202c', '\u202d', '\u202e', '\u2066', '\u2067', '\u2068', '\u2069', '\u200e', '\u200f', '/', '\\':
			return true
		}
	}
	return false
}

// accepts lists, per extension, what the content may be. An extension that is
// not here is not checked for a type mismatch (the service that stores the
// file decides whether it supports the type).
var accepts = map[string][]kind{
	".pdf":  {kPDF},
	".docx": {kZIP}, ".xlsx": {kZIP}, ".pptx": {kZIP}, ".docm": {kZIP}, ".xlsm": {kZIP}, ".pptm": {kZIP},
	".odt": {kZIP}, ".ods": {kZIP}, ".odp": {kZIP}, ".epub": {kZIP}, ".zip": {kZIP},
	".doc": {kOLE, kZIP, kRTF}, ".xls": {kOLE, kZIP, kText}, ".ppt": {kOLE, kZIP},
	".rtf": {kRTF},
	".png": {kPNG}, ".jpg": {kJPEG}, ".jpeg": {kJPEG}, ".gif": {kGIF}, ".webp": {kWEBP}, ".bmp": {kBMP},
	".tif": {kTIFF}, ".tiff": {kTIFF},
	".gz":   {kGZIP},
	".wasm": {kWASM},
	".txt":  {kText}, ".md": {kText}, ".markdown": {kText}, ".csv": {kText}, ".tsv": {kText}, ".json": {kText},
	".xml": {kText}, ".html": {kText}, ".htm": {kText}, ".yaml": {kText}, ".yml": {kText}, ".log": {kText},
	".srt": {kText}, ".vtt": {kText}, ".ini": {kText}, ".toml": {kText}, ".tex": {kText}, ".rst": {kText},
}

func kindOK(ext string, got kind) (known, ok bool) {
	want, known := accepts[ext]
	if !known {
		return false, true
	}
	for _, k := range want {
		if k == got {
			return true, true
		}
	}
	return true, false
}
