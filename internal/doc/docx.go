package doc

import (
	"archive/zip"
	"bufio"
	"encoding/xml"
	"fmt"
	"io"
	"os"
	"strings"
)

// DocxBuilder packs images into a minimal .docx (OOXML) file.
// Each image goes on its own page (page break between images).
type DocxBuilder struct {
	images []DocxImage

	// pageBreakBefore emits page breaks via <w:pageBreakBefore/> on each
	// paragraph after the first, instead of an empty paragraph carrying a
	// <w:br w:type="page"/>. The empty-paragraph form renders as an extra
	// blank page in old WPS builds, while modern Word collapses it.
	pageBreakBefore bool
}

// DocxImage is a single JPEG page to embed in the DOCX.
type DocxImage struct {
	Data   []byte // JPEG bytes
	Width  int    // pixels
	Height int    // pixels
}

// Add adds a JPEG page.
func (b *DocxBuilder) Add(jpg []byte, w, h int) {
	b.images = append(b.images, DocxImage{Data: jpg, Width: w, Height: h})
}

// SetPageBreakBefore controls the page-break strategy. When true, each image
// paragraph after the first uses <w:pageBreakBefore/> — compatible with older
// WPS builds that would otherwise render an empty <w:br>-carrying paragraph as
// a blank page.
func (b *DocxBuilder) SetPageBreakBefore(v bool) { b.pageBreakBefore = v }

// writeTo writes the .docx file.
func (b *DocxBuilder) writeTo(w io.Writer) error {
	zw := zip.NewWriter(w)

	if err := writeFile(zw, "[Content_Types].xml", contentTypesXML); err != nil {
		return err
	}
	if err := writeFile(zw, "_rels/.rels", relsXML); err != nil {
		return err
	}

	docRels := buildDocRels(len(b.images))
	if err := writeFile(zw, "word/_rels/document.xml.rels", docRels); err != nil {
		return err
	}

	for i, img := range b.images {
		name := fmt.Sprintf("word/media/image%d.jpg", i+1)
		w, err := zw.Create(name)
		if err != nil {
			return err
		}
		if _, err := w.Write(img.Data); err != nil {
			return err
		}
	}

	docXML := b.buildDocumentXML()
	if err := writeFile(zw, "word/document.xml", docXML); err != nil {
		return err
	}

	return zw.Close()
}

func writeFile(zw *zip.Writer, name, content string) error {
	w, err := zw.Create(name)
	if err != nil {
		return err
	}
	_, err = w.Write([]byte(content))
	return err
}

const contentTypesXML = `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>
<Types xmlns="http://schemas.openxmlformats.org/package/2006/content-types">
  <Default Extension="rels" ContentType="application/vnd.openxmlformats-package.relationships+xml"/>
  <Default Extension="xml" ContentType="application/xml"/>
  <Default Extension="jpg" ContentType="image/jpeg"/>
  <Override PartName="/word/document.xml" ContentType="application/vnd.openxmlformats-officedocument.wordprocessingml.document.main+xml"/>
</Types>`

const relsXML = `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>
<Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships">
  <Relationship Id="rId1" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/officeDocument" Target="word/document.xml"/>
</Relationships>`

func buildDocRels(n int) string {
	var b strings.Builder
	b.WriteString(`<?xml version="1.0" encoding="UTF-8" standalone="yes"?>` + "\n")
	b.WriteString(`<Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships">` + "\n")
	for i := 1; i <= n; i++ {
		fmt.Fprintf(&b, `  <Relationship Id="rId%d" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/image" Target="media/image%d.jpg"/>`+"\n", i, i)
	}
	b.WriteString(`</Relationships>`)
	return b.String()
}

func pxToEMU(px int) int {
	return px * 9525
}

func (b *DocxBuilder) buildDocumentXML() string {
	var out strings.Builder
	out.WriteString(`<?xml version="1.0" encoding="UTF-8" standalone="yes"?>` + "\n")
	out.WriteString(`<w:document xmlns:w="http://schemas.openxmlformats.org/wordprocessingml/2006/main"`)
	out.WriteString(` xmlns:r="http://schemas.openxmlformats.org/officeDocument/2006/relationships"`)
	out.WriteString(` xmlns:wp="http://schemas.openxmlformats.org/drawingml/2006/wordprocessingDrawing"`)
	out.WriteString(` xmlns:a="http://schemas.openxmlformats.org/drawingml/2006/main"`)
	out.WriteString(` xmlns:pic="http://schemas.openxmlformats.org/drawingml/2006/picture">` + "\n")
	out.WriteString(`<w:body>` + "\n")

	// A4 page size in EMU (11906 × 16838 twips).
	const pageEMUx = 7560310
	const pageEMUy = 10692130

	for i, img := range b.images {
		rID := i + 1
		cx := pxToEMU(img.Width)
		cy := pxToEMU(img.Height)

		// Scale the image to fill the full page (margins are zeroed below).
		maxCX := pageEMUx
		maxCY := pageEMUy

		if cx > maxCX || cy > maxCY {
			scaleX := float64(maxCX) / float64(cx)
			scaleY := float64(maxCY) / float64(cy)
			scale := scaleX
			if scaleY < scaleX {
				scale = scaleY
			}
			cx = int(float64(cx) * scale)
			cy = int(float64(cy) * scale)
		}

		out.WriteString(`<w:p>` + "\n")
		if b.pageBreakBefore && i > 0 {
			out.WriteString(`  <w:pPr><w:pageBreakBefore/></w:pPr>` + "\n")
		}
		out.WriteString(`  <w:r>` + "\n")
		out.WriteString(`    <w:drawing>` + "\n")
		fmt.Fprintf(&out, `      <wp:inline distT="0" distB="0" distL="0" distR="0">`+"\n")
		fmt.Fprintf(&out, `        <wp:extent cx="%d" cy="%d"/>`+"\n", cx, cy)
		fmt.Fprintf(&out, `        <wp:docPr id="%d" name="Image%d"/>`+"\n", rID, rID)
		fmt.Fprintf(&out, `        <a:graphic xmlns:a="http://schemas.openxmlformats.org/drawingml/2006/main">`+"\n")
		fmt.Fprintf(&out, `          <a:graphicData uri="http://schemas.openxmlformats.org/drawingml/2006/picture">`+"\n")
		fmt.Fprintf(&out, `            <pic:pic>`+"\n")
		fmt.Fprintf(&out, `              <pic:nvPicPr>`+"\n")
		fmt.Fprintf(&out, `                <pic:cNvPr id="%d" name="Image%d"/>`+"\n", rID, rID)
		fmt.Fprintf(&out, `                <pic:cNvPicPr/>`+"\n")
		fmt.Fprintf(&out, `              </pic:nvPicPr>`+"\n")
		fmt.Fprintf(&out, `              <pic:blipFill>`+"\n")
		fmt.Fprintf(&out, `                <a:blip r:embed="rId%d"/>`+"\n", rID)
		fmt.Fprintf(&out, `                <a:stretch><a:fillRect/></a:stretch>`+"\n")
		fmt.Fprintf(&out, `              </pic:blipFill>`+"\n")
		fmt.Fprintf(&out, `              <pic:spPr>`+"\n")
		fmt.Fprintf(&out, `                <a:xfrm><a:off x="0" y="0"/><a:ext cx="%d" cy="%d"/></a:xfrm>`+"\n", cx, cy)
		fmt.Fprintf(&out, `                <a:prstGeom prst="rect"><a:avLst/></a:prstGeom>`+"\n")
		fmt.Fprintf(&out, `              </pic:spPr>`+"\n")
		fmt.Fprintf(&out, `            </pic:pic>`+"\n")
		fmt.Fprintf(&out, `          </a:graphicData>`+"\n")
		fmt.Fprintf(&out, `        </a:graphic>`+"\n")
		fmt.Fprintf(&out, `      </wp:inline>`+"\n")
		fmt.Fprintf(&out, `    </w:drawing>`+"\n")
		fmt.Fprintf(&out, `  </w:r>`+"\n")
		fmt.Fprintf(&out, `</w:p>`+"\n")

		if !b.pageBreakBefore && i < len(b.images)-1 {
			out.WriteString(`<w:p><w:r><w:br w:type="page"/></w:r></w:p>` + "\n")
		}
	}

	out.WriteString(`  <w:sectPr>` + "\n")
	out.WriteString(`    <w:pgSz w:w="11906" w:h="16838"/>` + "\n")
	out.WriteString(`    <w:pgMar w:top="0" w:right="0" w:bottom="0" w:left="0"/>` + "\n")
	out.WriteString(`  </w:sectPr>` + "\n")
	out.WriteString(`</w:body>` + "\n")
	out.WriteString(`</w:document>` + "\n")
	return out.String()
}

// SaveDocx saves the builder to a file path using a bufio.Writer.
func SaveDocx(path string, b *DocxBuilder) error {
	f, err := os.Create(path)
	if err != nil {
		return fmt.Errorf("create docx: %w", err)
	}

	bw := bufio.NewWriter(f)
	if err := b.writeTo(bw); err != nil {
		f.Close()
		return fmt.Errorf("write docx: %w", err)
	}
	if err := bw.Flush(); err != nil {
		f.Close()
		return fmt.Errorf("flush docx: %w", err)
	}
	if err := f.Close(); err != nil {
		return fmt.Errorf("close docx: %w", err)
	}
	return nil
}

// escapeXML escapes special XML characters.
func escapeXML(s string) string {
	var b strings.Builder
	xml.Escape(&b, []byte(s))
	return b.String()
}
