package doc

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/xml"
	"fmt"
	"image"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"docutil/internal/ocr"
)

// DOCX namespace URIs.
const (
	nsW = "http://schemas.openxmlformats.org/wordprocessingml/2006/main"
	nsA = "http://schemas.openxmlformats.org/drawingml/2006/main"
	nsR = "http://schemas.openxmlformats.org/officeDocument/2006/relationships"
	nsV = "urn:schemas-microsoft-com:vml"
	nsO = "urn:schemas-microsoft-com:office:office"
)

// ── Public types ──────────────────────────────────────────────────────────────

// ExtractResult holds the text extracted from a document plus the average
// OCR confidence across the document.
type ExtractResult struct {
	Text          string   `json:"text"`
	OCRConfidence float64  `json:"ocr_confidence"`
	HasSeal       bool     `json:"has_seal"`
	SealText      []string `json:"seal_text"`
}

// ── File-type detection ───────────────────────────────────────────────────────

// IsDocx returns true when path is a DOCX (OOXML) file.
// Detection: reads the first 4 bytes — ZIP files start with "PK".
// For ZIP files, checks that the archive contains word/document.xml to
// distinguish DOCX from other ZIP-based formats (ODT, EPUB, etc.).
func IsDocx(path string) bool {
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	defer f.Close()

	var magic [4]byte
	n, _ := io.ReadFull(f, magic[:])
	if n < 4 {
		return false
	}

	// ZIP magic.
	if magic[0] != 'P' || magic[1] != 'K' {
		return false
	}

	// Verify it has word/document.xml.
	info, err := f.Stat()
	if err != nil {
		return false
	}
	zr, err := zip.NewReader(f, info.Size())
	if err != nil {
		return false
	}
	for _, entry := range zr.File {
		if entry.Name == "word/document.xml" {
			return true
		}
	}
	return false
}

// IsOLE2File returns true when path is an OLE2 Compound Document Binary file
// (the legacy Microsoft Office container format: .doc, .xls, .ppt, etc.).
// Detection reads the 8-byte OLE2 header magic D0 CF 11 E0 A1 B1 1A E1.
func IsOLE2File(path string) bool {
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	defer f.Close()

	var magic [8]byte
	n, _ := io.ReadFull(f, magic[:])
	if n < 8 {
		return false
	}
	return bytes.Equal(magic[:], []byte{0xD0, 0xCF, 0x11, 0xE0, 0xA1, 0xB1, 0x1A, 0xE1})
}

// IsImage returns true when path contains a decodable image.  Detection is by
// content (image.DecodeConfig), not filename extension, so files with a wrong
// or missing extension are still recognised.
func IsImage(path string) bool {
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	defer f.Close()

	_, _, err = image.DecodeConfig(f)
	return err == nil
}

// ── ConfTracker ───────────────────────────────────────────────────────────────

// ConfTracker accumulates text and weighted confidence for a document.
type ConfTracker struct {
	sb           strings.Builder
	totalChars   int
	weightedConf float64
	sealTexts    []string
	sealDetected bool
}

// AddNative appends lines from a native text source (MuPDF text layer or DOCX
// paragraph text). Native text has confidence 1.0.
func (c *ConfTracker) AddNative(lines []string) {
	for _, l := range lines {
		c.sb.WriteString(l)
		c.sb.WriteByte('\n')
		chars := len([]rune(l))
		c.weightedConf += 1.0 * float64(chars)
		c.totalChars += chars
	}
}

// AddOCR appends OCR lines with the given per-line confidence.
func (c *ConfTracker) AddOCR(lines []string, conf float64) {
	for _, l := range lines {
		c.sb.WriteString(l)
		c.sb.WriteByte('\n')
		chars := len([]rune(l))
		c.weightedConf += conf * float64(chars)
		c.totalChars += chars
	}
}

// AddSeal appends seal texts found on the page.
func (c *ConfTracker) AddSeal(texts []string) {
	c.sealTexts = append(c.sealTexts, texts...)
}

// MarkSealDetected records that a seal was detected, independent of whether its
// text could be recognised.
func (c *ConfTracker) MarkSealDetected() {
	c.sealDetected = true
}

// PageSep adds a blank line between pages (no confidence contribution).
func (c *ConfTracker) PageSep() {
	// Only add separator when there is already content.
	if c.totalChars > 0 {
		c.sb.WriteByte('\n')
	}
}

// Result returns the accumulated extraction result.
func (c *ConfTracker) Result() *ExtractResult {
	conf := 1.0
	if c.totalChars > 0 {
		conf = c.weightedConf / float64(c.totalChars)
	}
	sealTexts := c.sealTexts
	if sealTexts == nil {
		sealTexts = []string{}
	}
	hasSeal := c.sealDetected
	return &ExtractResult{
		Text:          c.sb.String(),
		OCRConfidence: conf,
		HasSeal:       hasSeal,
		SealText:      sealTexts,
	}
}

// ── DOCX text extraction ──────────────────────────────────────────────────────

// DocxSegment represents a content segment inside a WordprocessingML part.
// A segment is either a text paragraph or an embedded image reference.
type DocxSegment struct {
	Text  string // paragraph text (may be empty for image-only runs)
	Image string // image reference: an rId ("rId5") to resolve via the part's
	// .rels, or a package-relative path (VML src="media/image1.png").
}

// ExtractDocxText extracts text from a DOCX by reading the main document body
// plus headers, footers, footnotes and endnotes, and OCR-ing any embedded
// images in document order.
func ExtractDocxText(ctx context.Context, path string) (*ExtractResult, error) {
	zr, err := zip.OpenReader(path)
	if err != nil {
		return nil, fmt.Errorf("open DOCX: %w", err)
	}
	defer zr.Close()

	var ocrEngine *ocr.Engine
	var sealDetector *ocr.SealDetector
	defer func() {
		if ocrEngine != nil {
			ocrEngine.Release()
		}
		if sealDetector != nil {
			sealDetector.Release()
		}
	}()
	tr := &ConfTracker{}

	// 1. Main document body.
	if err := extractDocxPart(ctx, zr, "word/document.xml", tr, &ocrEngine, &sealDetector); err != nil {
		return nil, err
	}

	// 2. Headers and footers (word/header*.xml, word/footer*.xml). These are
	// referenced from the body via <w:headerReference>/<w:footerReference>, but
	// enumerating every header*/footer* part directly is simpler and captures
	// parts that are orphaned (not referenced by any section).
	if err := extractDocxPartsByPrefix(ctx, zr, "word/header", tr, &ocrEngine, &sealDetector); err != nil {
		return nil, err
	}
	if err := extractDocxPartsByPrefix(ctx, zr, "word/footer", tr, &ocrEngine, &sealDetector); err != nil {
		return nil, err
	}

	// 3. Footnotes and endnotes.
	if err := extractDocxPart(ctx, zr, "word/footnotes.xml", tr, &ocrEngine, &sealDetector); err != nil {
		return nil, err
	}
	if err := extractDocxPart(ctx, zr, "word/endnotes.xml", tr, &ocrEngine, &sealDetector); err != nil {
		return nil, err
	}

	return tr.Result(), nil
}

// extractDocxPartsByPrefix processes every zip entry whose name matches
// prefix and has a ".xml" extension (e.g. word/header1.xml). Missing parts are
// silently skipped.
func extractDocxPartsByPrefix(ctx context.Context, zr *zip.ReadCloser, prefix string, tr *ConfTracker, enginePtr **ocr.Engine, sealPtr **ocr.SealDetector) error {
	// Gather matching entries first; zip has no directory listing API, so walk
	// the central directory.
	var names []string
	for _, f := range zr.File {
		name := f.Name
		if strings.HasPrefix(name, prefix) && strings.HasSuffix(name, ".xml") {
			names = append(names, name)
		}
	}
	sort.Strings(names)
	for _, name := range names {
		if err := extractDocxPart(ctx, zr, name, tr, enginePtr, sealPtr); err != nil {
			return err
		}
	}
	return nil
}

// extractDocxPart extracts text and images from a single WordprocessingML part
// (document.xml, a header, a footer, a footnote or endnote part).
func extractDocxPart(ctx context.Context, zr *zip.ReadCloser, partName string, tr *ConfTracker, enginePtr **ocr.Engine, sealPtr **ocr.SealDetector) error {
	// Resolve the part's own relationships: word/document.xml → word/_rels/
	// document.xml.rels, word/header1.xml → word/_rels/header1.xml.rels, etc.
	relTargets := map[string]string{}
	if relsName := relsPathForPart(partName); relsName != "" {
		if rels, err := parseRelsFromZip(zr, relsName); err == nil {
			relTargets = rels
		} else {
			slog.WarnContext(ctx, "parse rels failed", "part", partName, "rels", relsName, "error", err)
		}
	}

	f, err := OpenZipFile(zr, partName)
	if err != nil {
		// Missing optional part (e.g. no footnotes) is not an error.
		if strings.Contains(err.Error(), "not found") {
			return nil
		}
		return fmt.Errorf("open %s: %w", partName, err)
	}
	segments, err := ParseDocumentXML(f)
	f.Close()
	if err != nil {
		return fmt.Errorf("parse %s: %w", partName, err)
	}

	// Count text vs image segments for an upfront progress estimate.
	var textCount, imgCount int
	for _, seg := range segments {
		if seg.Text != "" {
			textCount++
		} else if seg.Image != "" {
			imgCount++
		}
	}
	if textCount > 0 || imgCount > 0 {
		slog.InfoContext(ctx, "docx part parsed",
			"part", partName,
			"text_segments", textCount,
			"image_segments", imgCount,
		)
	}

	for i, seg := range segments {
		if seg.Text != "" {
			tr.AddNative([]string{seg.Text})
			continue
		}
		if seg.Image == "" {
			continue
		}

		mediaPath, ok := resolveImageRef(seg.Image, partName, relTargets)
		if !ok {
			slog.WarnContext(ctx, "docx image relationship not found", "part", partName, "ref", seg.Image)
			continue
		}

		imgStart := time.Now()
		slog.InfoContext(ctx, "docx image OCR started",
			"part", partName,
			"image_index", i+1,
			"image_total", len(segments),
			"media", mediaPath,
		)

		ocrLines, conf, sealTexts, sealDetected, err := ocrImageWithSealFromZip(ctx, zr, mediaPath, enginePtr, sealPtr)
		if err != nil {
			// Skip images that cannot be decoded (e.g. EMF/WMF)
			// or produced no text and no seals.
			slog.WarnContext(ctx, "docx image OCR skipped",
				"media", mediaPath,
				"error", err,
				"duration_ms", time.Since(imgStart).Milliseconds(),
			)
			continue
		}
		slog.InfoContext(ctx, "docx image OCR done",
			"part", partName,
			"image_index", i+1,
			"image_total", len(segments),
			"media", mediaPath,
			"text_chars", totalChars(ocrLines),
			"seal_detected", sealDetected,
			"duration_ms", time.Since(imgStart).Milliseconds(),
		)
		tr.AddOCR(ocrLines, conf)
		if sealDetected {
			tr.MarkSealDetected()
		}
		if len(sealTexts) > 0 {
			tr.AddSeal(sealTexts)
		}
	}

	return nil
}

// relsPathForPart derives the .rels path for a given part, e.g.
// "word/document.xml" → "word/_rels/document.xml.rels",
// "word/header1.xml"  → "word/_rels/header1.xml.rels".
func relsPathForPart(partName string) string {
	dir := filepath.Dir(partName)
	base := filepath.Base(partName)
	return filepath.ToSlash(filepath.Join(dir, "_rels", base+".rels"))
}

// resolveImageRef resolves a segment image reference to a package-relative zip
// entry path. References that begin with "rId" (or look like a relationship id
// generally) are resolved via the part's rels map; anything else is treated as
// an already-package-relative path (e.g. a VML src attribute that was
// normalised by vmlSrcToPackagePath).
func resolveImageRef(ref, partName string, relTargets map[string]string) (string, bool) {
	if ref == "" {
		return "", false
	}
	// Relationship ids are "rId1", "rId5", etc. Anything else is a path.
	if target, ok := relTargets[ref]; ok {
		return target, true
	}
	// A bare package-relative path (VML src, already normalised). Leave it
	// as-is; it is already package-relative.
	if strings.HasPrefix(ref, "word/") || strings.HasPrefix(ref, "media/") || strings.HasPrefix(ref, "/") {
		return strings.TrimPrefix(ref, "/"), true
	}
	return "", false
}

// vmlSrcToPackagePath converts a VML src="..." value to a package-relative
// path. VML src may be relative to the part directory, so "media/image1.png"
// (relative to word/) becomes "word/media/image1.png"; an already-package
// absolute path ("/word/media/image1.png") is normalised by resolveRelsTarget.
func vmlSrcToPackagePath(src string) string {
	src = strings.TrimSpace(src)
	if src == "" {
		return ""
	}
	return resolveRelsTarget(src)
}

// ── DOCX parsing helpers ──────────────────────────────────────────────────────

// totalChars returns the total rune count across all strings.
func totalChars(lines []string) int {
	n := 0
	for _, l := range lines {
		n += len([]rune(l))
	}
	return n
}

// parseRelsFromZip reads a .rels file (e.g. "word/_rels/document.xml.rels") and
// returns a map from relationship id (e.g. "rId5") to its resolved target path
// inside the package. Targets are resolved relative to the part directory.
func parseRelsFromZip(zr *zip.ReadCloser, relsFile string) (map[string]string, error) {
	f, err := OpenZipFile(zr, relsFile)
	if err != nil {
		// No rels file means no relationships, which is valid.
		return map[string]string{}, nil
	}
	defer f.Close()

	data, err := io.ReadAll(f)
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", relsFile, err)
	}

	type relationship struct {
		ID     string `xml:"Id,attr"`
		Target string `xml:"Target,attr"`
	}
	type relationships struct {
		Rels []relationship `xml:"Relationship"`
	}

	var rels relationships
	if err := xml.Unmarshal(data, &rels); err != nil {
		return nil, fmt.Errorf("unmarshal %s: %w", relsFile, err)
	}

	// The part's directory is the .rels file's parent's parent:
	// "word/_rels/document.xml.rels" → "word".
	partDir := filepath.Dir(filepath.Dir(relsFile))

	// Resolve targets relative to the part directory, mirroring OPC
	// relationship-resolution rules. Relationship targets are URIs; for the
	// common case of "media/image1.png" from a word/ part the target resolves
	// to "word/media/image1.png". A leading "/" is an absolute package path
	// (minus the slash). External targets (with a scheme) are left untouched.
	out := make(map[string]string, len(rels.Rels))
	for _, r := range rels.Rels {
		out[r.ID] = resolveRelsTargetRelative(r.Target, partDir)
	}
	return out, nil
}

// resolveRelsTarget resolves a relationship target URI relative to the "word/"
// directory (the default part directory for document.xml). Kept for backwards
// compatibility with callers that pass targets already scoped to word/.
func resolveRelsTarget(target string) string {
	return resolveRelsTargetRelative(target, "word")
}

// resolveRelsTargetRelative resolves a relationship target URI to a
// package-internal zip entry path, relative to the given part directory.
func resolveRelsTargetRelative(target, partDir string) string {
	if target == "" {
		return ""
	}
	// Scheme-qualified URI (http://, file://, etc.) — external, keep as-is.
	if i := strings.IndexByte(target, ':'); i > 0 {
		return target
	}
	target = filepath.ToSlash(filepath.FromSlash(target))
	if strings.HasPrefix(target, "/") {
		return strings.TrimLeft(target, "/")
	}
	return filepath.ToSlash(filepath.Join(partDir, target))
}

// ParseDocumentXML extracts text and image references from a DOCX
// document.xml body, preserving document order.
//
// It walks the XML tree with xml.Decoder, collecting <w:t> text runs within
// each <w:p> paragraph and detecting image references (<a:blip> and VML
// <v:imagedata>). Each paragraph becomes one segment: text, an image, or
// (rarely) both when a paragraph mixes runs and a drawing.
//
// Beyond the main body flow, it also descends into:
//   - <w:txbxContent> — text boxes (VML and DrawingML both wrap their text in
//     this element), so boxed text is extracted instead of dropped.
//   - <w:tbl> — tables; each cell's paragraphs are extracted in order.
//
// Text-level markup is handled too: <w:tab/> and <w:cr/> emit a tab/newline,
// <w:br/> emits a newline, and <w:sym w:char="…"/> / <w:noBreakHyphen/> emit
// their glyph characters (the hyphen elements are preserved to keep compound
// words intact).
func ParseDocumentXML(r io.Reader) ([]DocxSegment, error) {
	decoder := xml.NewDecoder(r)
	segments := []DocxSegment{}
	if err := parseWordprocessingMLBody(decoder, &segments); err != nil {
		return nil, err
	}
	return segments, nil
}

// parseWordprocessingMLBody parses tokens until the end of the current XML
// subtree, appending the text/image segments it finds to segments. It is
// called recursively for text boxes and table cells.
func parseWordprocessingMLBody(decoder *xml.Decoder, segments *[]DocxSegment) error {
	var curText strings.Builder
	var imageRIDs []string
	var inP, inT bool

	flushParagraph := func() {
		if !inP {
			return
		}
		FlushParagraph(segments, &curText, imageRIDs)
		inP = false
		inT = false
	}

	for {
		tok, err := decoder.Token()
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}

		switch t := tok.(type) {
		case xml.StartElement:
			switch {
			case t.Name.Space == nsW && t.Name.Local == "p":
				// New paragraph.
				curText.Reset()
				imageRIDs = nil
				inP = true

			case t.Name.Space == nsW && t.Name.Local == "t":
				inT = true

			case t.Name.Space == nsW && t.Name.Local == "br":
				// Line break inside a paragraph.
				if inP {
					curText.WriteByte('\n')
				}

			case t.Name.Space == nsW && t.Name.Local == "cr":
				// Carriage return inside a run.
				if inP {
					curText.WriteByte('\n')
				}

			case t.Name.Space == nsW && t.Name.Local == "tab":
				// Tab character inside a run.
				if inP {
					curText.WriteByte('\t')
				}

			case t.Name.Space == nsW && t.Name.Local == "sym":
				// <w:sym w:char="F0B7"/> — a symbol run with an explicit glyph.
				if inP {
					for _, attr := range t.Attr {
						if attr.Name.Space == nsW && attr.Name.Local == "char" {
							curText.WriteString(attr.Value)
						}
					}
				}

			case t.Name.Space == nsW && t.Name.Local == "noBreakHyphen":
				// Non-breaking hyphen.
				if inP {
					curText.WriteByte('-')
				}

			case t.Name.Space == nsW && t.Name.Local == "softHyphen":
				// Soft hyphen: represent it so the word stays joinable but the
				// break location is preserved.
				if inP {
					curText.WriteRune('­')
				}

			case t.Name.Space == nsA && t.Name.Local == "blip":
				// DrawingML image reference: r:embed="rId5".
				if inP {
					for _, attr := range t.Attr {
						if attr.Name.Space == nsR && attr.Name.Local == "embed" {
							imageRIDs = append(imageRIDs, attr.Value)
						}
					}
				}

			case t.Name.Space == nsV && t.Name.Local == "imagedata":
				// Legacy VML image references. Word has historically emitted
				// several flavours of this element:
				//
				//   <v:imagedata r:id="rId5"/>                       (most common)
				//   <v:imagedata o:relid="rId5"/>                    (older Word)
				//   <v:imagedata src="media/image1.png"/>            (rare; direct path)
				//
				// The first two resolve through word/_rels/document.xml.rels;
				// the last carries a package path directly and is stored as-is
				// so ExtractDocxText can open it without a relationship entry.
				if inP {
					for _, attr := range t.Attr {
						switch {
						case attr.Name.Space == nsR && (attr.Name.Local == "id" || attr.Name.Local == "embed"):
							imageRIDs = append(imageRIDs, attr.Value)
						case attr.Name.Space == nsO && attr.Name.Local == "relid":
							imageRIDs = append(imageRIDs, attr.Value)
						case attr.Name.Space == "" && attr.Name.Local == "src":
							imageRIDs = append(imageRIDs, vmlSrcToPackagePath(attr.Value))
						}
					}
				}

			case t.Name.Space == nsW && t.Name.Local == "txbxContent":
				// A text box's contents. The <w:p> that holds the box has
				// already been flushed; recursively parse the boxed paragraphs
				// so their text is preserved in order.
				flushParagraph()
				if err := parseWordprocessingMLBody(decoder, segments); err != nil {
					return err
				}

			case t.Name.Space == nsW && t.Name.Local == "tc":
				// A table cell. Its paragraphs are independent of the outer
				// flow, so flush the current paragraph first and recurse.
				flushParagraph()
				if err := parseWordprocessingMLBody(decoder, segments); err != nil {
					return err
				}
			}

		case xml.EndElement:
			switch {
			case t.Name.Space == nsW && t.Name.Local == "p":
				flushParagraph()

			case t.Name.Space == nsW && t.Name.Local == "t":
				inT = false
			}

		case xml.CharData:
			if inP && inT {
				curText.Write(t)
			}
		}
	}
}

// FlushParagraph appends the accumulated paragraph content as segments (text
// first, then each image in document order) and clears the accumulator.
func FlushParagraph(segments *[]DocxSegment, curText *strings.Builder, imageRIDs []string) {
	if curText.Len() > 0 {
		*segments = append(*segments, DocxSegment{Text: curText.String()})
		curText.Reset()
	}
	for _, rid := range imageRIDs {
		if rid != "" {
			*segments = append(*segments, DocxSegment{Image: rid})
		}
	}
}

// ── Legacy .doc (OLE2) conversion ─────────────────────────────────────────────

// sofficeTimeout caps how long a single LibreOffice conversion may run.
const sofficeTimeout = 60 * time.Second

// sofficePath returns the path to the LibreOffice binary, honouring the
// SOFFICE_PATH env var (default /usr/bin/soffice).
func sofficePath() string {
	if p := os.Getenv("SOFFICE_PATH"); p != "" {
		return p
	}
	return "/usr/bin/soffice"
}

// ConvertOLE2ToDocx converts a legacy Office file (.doc) to .docx using
// LibreOffice headless. It returns the path to the generated .docx file and a
// cleanup function that removes both the file and its containing temp directory.
func ConvertOLE2ToDocx(ctx context.Context, srcPath string) (docxPath string, cleanup func(), _ error) {
	soffice := sofficePath()
	if _, err := os.Stat(soffice); err != nil {
		return "", nil, fmt.Errorf("libreoffice not found at %s (set SOFFICE_PATH to its location): %w", soffice, err)
	}

	outDir, err := os.MkdirTemp("", "docutil-lo-*")
	if err != nil {
		return "", nil, fmt.Errorf("create temp dir: %w", err)
	}
	cleanup = func() { os.RemoveAll(outDir) }

	ctx, cancel := context.WithTimeout(ctx, sofficeTimeout)
	defer cancel()

	cmd := exec.CommandContext(ctx, soffice,
		"--headless",
		"--convert-to", "docx",
		"--outdir", outDir,
		srcPath,
	)
	out, runErr := cmd.CombinedOutput()
	if runErr != nil {
		os.RemoveAll(outDir)
		if ctx.Err() == context.DeadlineExceeded {
			return "", nil, fmt.Errorf("libreoffice conversion timed out after %s: %w", sofficeTimeout, runErr)
		}
		return "", nil, fmt.Errorf("libreoffice conversion failed: %w (output: %s)", runErr, strings.TrimSpace(string(out)))
	}

	// The output file is named after the source basename with a .docx extension.
	base := filepath.Base(srcPath)
	ext := filepath.Ext(base)
	stem := strings.TrimSuffix(base, ext)
	docxPath = filepath.Join(outDir, stem+".docx")
	if _, err := os.Stat(docxPath); err != nil {
		os.RemoveAll(outDir)
		return "", nil, fmt.Errorf("libreoffice produced no .docx output (output: %s)", strings.TrimSpace(string(out)))
	}

	slog.InfoContext(ctx, "libreoffice converted legacy document", "src", base, "out", filepath.Base(docxPath))
	return docxPath, cleanup, nil
}

// ConvertToPdf converts an Office document (DOCX or legacy .doc OLE2) to PDF
// using LibreOffice headless. It accepts either an OOXML (.docx) or OLE2 (.doc)
// file and returns the path to the generated .pdf plus a cleanup function.
func ConvertToPdf(ctx context.Context, srcPath string) (pdfPath string, cleanup func(), _ error) {
	soffice := sofficePath()
	if _, err := os.Stat(soffice); err != nil {
		return "", nil, fmt.Errorf("libreoffice not found at %s (set SOFFICE_PATH to its location): %w", soffice, err)
	}

	outDir, err := os.MkdirTemp("", "docutil-lo-*")
	if err != nil {
		return "", nil, fmt.Errorf("create temp dir: %w", err)
	}
	cleanup = func() { os.RemoveAll(outDir) }

	ctx, cancel := context.WithTimeout(ctx, sofficeTimeout)
	defer cancel()

	cmd := exec.CommandContext(ctx, soffice,
		"--headless",
		"--convert-to", "pdf",
		"--outdir", outDir,
		srcPath,
	)
	out, runErr := cmd.CombinedOutput()
	if runErr != nil {
		os.RemoveAll(outDir)
		if ctx.Err() == context.DeadlineExceeded {
			return "", nil, fmt.Errorf("libreoffice conversion timed out after %s: %w", sofficeTimeout, runErr)
		}
		return "", nil, fmt.Errorf("libreoffice conversion failed: %w (output: %s)", runErr, strings.TrimSpace(string(out)))
	}

	// The output file is named after the source basename with a .pdf extension.
	base := filepath.Base(srcPath)
	ext := filepath.Ext(base)
	stem := strings.TrimSuffix(base, ext)
	pdfPath = filepath.Join(outDir, stem+".pdf")
	if _, err := os.Stat(pdfPath); err != nil {
		os.RemoveAll(outDir)
		return "", nil, fmt.Errorf("libreoffice produced no .pdf output (output: %s)", strings.TrimSpace(string(out)))
	}

	slog.InfoContext(ctx, "libreoffice converted document to pdf", "src", base, "out", filepath.Base(pdfPath))
	return pdfPath, cleanup, nil
}

// ExtractOLE2Text converts a legacy Office file (.doc) to .docx via
// LibreOffice headless, then extracts text from the result.  All temporary files
// are cleaned up before return.
func ExtractOLE2Text(ctx context.Context, path string) (*ExtractResult, error) {
	docxTmp, cleanup, err := ConvertOLE2ToDocx(ctx, path)
	if err != nil {
		return nil, err
	}
	defer cleanup()

	return ExtractDocxText(ctx, docxTmp)
}

// ── Standalone image extraction ────────────────────────────────────────────────

// ExtractImageText runs OCR + seal detection on a standalone image file and
// returns the result in the same shape as document extraction.
func ExtractImageText(ctx context.Context, path string) (*ExtractResult, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read image: %w", err)
	}

	var ocrEngine *ocr.Engine
	var sealDetector *ocr.SealDetector
	defer func() {
		if ocrEngine != nil {
			ocrEngine.Release()
		}
		if sealDetector != nil {
			sealDetector.Release()
		}
	}()

	lines, conf, sealTexts, sealDetected, err := OCRImageBytesWithSeal(ctx, data, &ocrEngine, &sealDetector)
	if err != nil {
		return nil, err
	}

	tr := &ConfTracker{}
	tr.AddOCR(lines, conf)
	if sealDetected {
		tr.MarkSealDetected()
	}
	if len(sealTexts) > 0 {
		tr.AddSeal(sealTexts)
	}
	return tr.Result(), nil
}

// ── Zip helpers ───────────────────────────────────────────────────────────────

// OpenZipFile opens a named file from a zip archive.
func OpenZipFile(zr *zip.ReadCloser, name string) (io.ReadCloser, error) {
	for _, f := range zr.File {
		if f.Name == name {
			return f.Open()
		}
	}
	return nil, fmt.Errorf("%s not found in archive", name)
}

// ── Image OCR helper ──────────────────────────────────────────────────────────

// ocrImageWithSealFromZip reads an image from a zip archive, decodes it to
// RGBA, runs OCR and seal detection on it. enginePtr and sealPtr are
// lazily-initialised. Returns cleaned text lines, average confidence, any seal
// texts detected, whether a seal was detected, and an error.
func ocrImageWithSealFromZip(ctx context.Context, zr *zip.ReadCloser, mediaPath string, enginePtr **ocr.Engine, sealPtr **ocr.SealDetector) ([]string, float64, []string, bool, error) {
	f, err := OpenZipFile(zr, mediaPath)
	if err != nil {
		return nil, 0, nil, false, err
	}
	defer f.Close()

	data, err := io.ReadAll(f)
	if err != nil {
		return nil, 0, nil, false, fmt.Errorf("read %s: %w", mediaPath, err)
	}

	return OCRImageBytesWithSeal(ctx, data, enginePtr, sealPtr)
}
