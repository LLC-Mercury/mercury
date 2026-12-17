package filescan

import (
	"archive/zip"
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
)

// Limits for archives, and for the Office formats that are zip files inside.
// A real document stays far below all of them.
const (
	maxEntries       = 5000
	maxTotalBytes    = 512 << 20 // everything unpacked
	maxEntryRatio    = 250       // unpacked / packed, per entry
	ratioFloor       = 1 << 20   // entries smaller than this may compress as well as they like
	maxOverallRatio  = 250
	overallRatioFrom = 8 << 20
)

var archiveExt = setOf(".zip", ".jar", ".7z", ".rar", ".gz", ".tgz", ".tar", ".bz2", ".xz", ".zst", ".cab", ".war", ".apk")

// Entries that are certainly not archives are not opened to look inside.
var plainExt = setOf(".xml", ".rels", ".png", ".jpg", ".jpeg", ".gif", ".emf", ".wmf", ".txt", ".json", ".css", ".html", ".htm", ".svg", ".bmp", ".tif", ".tiff", ".webp", ".dat", ".rdf", ".jpe", ".wdp")

// checkZip inspects a zip container: entry count, sizes and ratios (declared
// and, by really unpacking, actual), nested archives, unsafe paths, macros
// and whether an OOXML file has the parts of its type.
func checkZip(ctx context.Context, r io.ReaderAt, size int64, ext string, blockMacros bool) *Rejected {
	zr, err := zip.NewReader(r, size)
	if err != nil {
		return reject(RuleArchiveInvalid, "the archive is damaged or not a valid zip file")
	}
	if len(zr.File) > maxEntries {
		return reject(RuleArchiveEntries, fmt.Sprintf("the archive has %d entries (the limit is %d)", len(zr.File), maxEntries))
	}
	var declared uint64
	parts := map[string]bool{}
	hasMacros := false
	for _, f := range zr.File {
		name := strings.ReplaceAll(f.Name, `\`, "/")
		if strings.HasPrefix(name, "/") || name == ".." || strings.HasPrefix(name, "../") || strings.Contains(name, "/../") || strings.HasSuffix(name, "/..") {
			return reject(RuleArchivePath, "the archive has an entry with an unsafe path")
		}
		if f.Flags&1 != 0 {
			return reject(RuleArchiveEncrypted, "the archive is password protected, so it cannot be checked")
		}
		if i := strings.IndexByte(name, '/'); i > 0 {
			parts[name[:i+1]] = true
		}
		parts[name] = true
		if strings.HasSuffix(strings.ToLower(name), "vbaproject.bin") {
			hasMacros = true
		}
		if f.FileInfo().IsDir() {
			continue
		}
		declared += f.UncompressedSize64
		if declared > maxTotalBytes {
			return reject(RuleArchiveBomb, "the archive unpacks to more than 512 MB")
		}
		if f.UncompressedSize64 >= ratioFloor && f.CompressedSize64 > 0 && f.UncompressedSize64/f.CompressedSize64 > maxEntryRatio {
			return reject(RuleArchiveBomb, "the archive compresses suspiciously well (a possible archive bomb)")
		}
		if archiveExt[cleanExt(name)] {
			return reject(RuleArchiveNested, "the archive contains another archive")
		}
	}
	//nolint:gosec // archive sizes here are non-negative and limited by the surrounding checks
	if declared >= overallRatioFrom && uint64(size) > 0 && declared/uint64(size) > maxOverallRatio {
		return reject(RuleArchiveBomb, "the archive compresses suspiciously well (a possible archive bomb)")
	}
	if blockMacros && (hasMacros || macroExt[ext]) {
		return reject(RuleMacros, "documents with macros are not allowed here")
	}
	if want := ooxmlPart[ext]; want != "" && (!parts[want] || !parts["[Content_Types].xml"]) {
		return reject(RuleTypeMismatch, fmt.Sprintf("the file is named %s but does not have the structure of that format", ext))
	}

	// What the headers promise is not proof: unpack everything into nothing,
	// counting, and look at the first bytes of each entry for a nested archive.
	var actual int64
	var head [4]byte
	for _, f := range zr.File {
		if f.FileInfo().IsDir() {
			continue
		}
		if err := ctx.Err(); err != nil {
			return reject(RuleScanFailed, "the check was cancelled")
		}
		rc, err := f.Open()
		if err != nil {
			continue // unsupported compression and the like: the extractor will say so
		}
		lim := int64(f.UncompressedSize64) + 1 //nolint:gosec // archive sizes here are non-negative and limited by the surrounding checks
		n, herr := io.ReadFull(io.LimitReader(rc, lim), head[:])
		total := int64(n)
		if n == 4 && !plainExt[cleanExt(f.Name)] && bytes.Equal(head[:], []byte("PK\x03\x04")) {
			_ = rc.Close()
			return reject(RuleArchiveNested, "the archive contains another archive")
		}
		c, cerr := io.Copy(io.Discard, io.LimitReader(rc, lim-total))
		total += c
		_ = rc.Close()
		if herr == io.EOF || herr == io.ErrUnexpectedEOF {
			herr = nil
		}
		if cerr == nil {
			cerr = herr
		}
		if errors.Is(cerr, zip.ErrFormat) {
			return reject(RuleArchiveBomb, "an entry unpacks to more than its header says (a possible archive bomb)")
		}
		if cerr != nil {
			return reject(RuleArchiveInvalid, "the archive is damaged")
		}
		//nolint:gosec // archive sizes here are non-negative and limited by the surrounding checks
		if uint64(total) > f.UncompressedSize64 {
			return reject(RuleArchiveBomb, "an entry unpacks to more than its header says (a possible archive bomb)")
		}
		if actual += total; actual > maxTotalBytes {
			return reject(RuleArchiveBomb, "the archive unpacks to more than 512 MB")
		}
	}
	return nil
}

var macroExt = setOf(".docm", ".xlsm", ".pptm", ".dotm", ".xltm", ".potm", ".ppsm", ".xlam", ".ppam")

// ooxmlPart is the folder every file of a type has.
var ooxmlPart = map[string]string{".docx": "word/", ".xlsx": "xl/", ".pptx": "ppt/", ".docm": "word/", ".xlsm": "xl/", ".pptm": "ppt/"}

// checkGzip unpacks into nothing and gives up at the size limit.
func checkGzip(r io.Reader) *Rejected {
	zr, err := gzip.NewReader(r)
	if err != nil {
		return reject(RuleArchiveInvalid, "the archive is damaged or not a valid gzip file")
	}
	n, err := io.Copy(io.Discard, io.LimitReader(zr, maxTotalBytes+1))
	if n > maxTotalBytes {
		return reject(RuleArchiveBomb, "the archive unpacks to more than 512 MB")
	}
	if err != nil && !errors.Is(err, io.EOF) && !errors.Is(err, io.ErrUnexpectedEOF) {
		return reject(RuleArchiveInvalid, "the archive is damaged")
	}
	return nil
}

// oleHasMacros looks for the names Office gives the macro storage of a legacy
// file: they are stored as UTF-16 in the compound file's directory.
func oleHasMacros(r io.ReaderAt, size int64) bool {
	pats := [][]byte{utf16le("_VBA_PROJECT"), utf16le("VBA\x00"), utf16le("PROJECTwm")}
	buf := make([]byte, 64<<10+64)
	var off int64
	carry := 0
	for off < size {
		n, err := r.ReadAt(buf[carry:], off)
		if n == 0 && err != nil {
			break
		}
		chunk := buf[:carry+n]
		for _, p := range pats {
			if bytes.Contains(chunk, p) {
				return true
			}
		}
		carry = min(len(chunk), 40)
		copy(buf, chunk[len(chunk)-carry:])
		off += int64(n)
		if err != nil {
			break
		}
	}
	return false
}

func utf16le(s string) []byte {
	b := make([]byte, 0, len(s)*2)
	for _, r := range s {
		b = append(b, byte(r), 0) //nolint:gosec // archive sizes here are non-negative and limited by the surrounding checks
	}
	return b
}
