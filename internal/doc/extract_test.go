package doc

import (
	"strings"
	"testing"
)

func TestConfTrackerNativeOnly(t *testing.T) {
	tr := &ConfTracker{}
	tr.AddNative([]string{"hello", "世界"})
	r := tr.Result()

	if r.Text != "hello\n世界\n" {
		t.Fatalf("text = %q, want %q", r.Text, "hello\n世界\n")
	}
	if r.OCRConfidence != 1.0 {
		t.Fatalf("confidence = %f, want 1.0", r.OCRConfidence)
	}
}

func TestConfTrackerOCROnly(t *testing.T) {
	tr := &ConfTracker{}
	tr.AddOCR([]string{"abc"}, 0.8)
	tr.AddOCR([]string{"defg"}, 0.6)
	r := tr.Result()

	if r.Text != "abc\ndefg\n" {
		t.Fatalf("text = %q", r.Text)
	}

	// char-weighted: "abc"=3*0.8 + "defg"=4*0.6 → (2.4+2.4)/7 = 0.6857...
	expected := (3*0.8 + 4*0.6) / 7.0
	if r.OCRConfidence < expected-0.001 || r.OCRConfidence > expected+0.001 {
		t.Fatalf("confidence = %f, want ~%f", r.OCRConfidence, expected)
	}
}

func TestConfTrackerMixed(t *testing.T) {
	tr := &ConfTracker{}
	tr.AddNative([]string{"原生文本"})  // 4 chars, conf=1.0
	tr.AddOCR([]string{"abc"}, 0.9) // 3 chars, conf=0.9
	r := tr.Result()

	// weighted: 4*1.0 + 3*0.9 = 6.7 / 7 = 0.9571...
	expected := (4*1.0 + 3*0.9) / 7.0
	if r.OCRConfidence < expected-0.001 || r.OCRConfidence > expected+0.001 {
		t.Fatalf("confidence = %f, want ~%f", r.OCRConfidence, expected)
	}
}

func TestConfTrackerEmpty(t *testing.T) {
	tr := &ConfTracker{}
	r := tr.Result()
	if r.Text != "" {
		t.Fatalf("text should be empty, got %q", r.Text)
	}
	if r.OCRConfidence != 1.0 {
		t.Fatalf("confidence should be 1.0 for empty doc, got %f", r.OCRConfidence)
	}
}

func TestConfTrackerSealDetectedWithoutText(t *testing.T) {
	tr := &ConfTracker{}
	tr.MarkSealDetected()
	r := tr.Result()
	if !r.HasSeal {
		t.Fatalf("HasSeal should be true after MarkSealDetected, got %v", r.HasSeal)
	}
	if len(r.SealText) != 0 {
		t.Fatalf("SealText should be empty, got %v", r.SealText)
	}
}

func TestConfTrackerNoSealByDefault(t *testing.T) {
	tr := &ConfTracker{}
	tr.AddNative([]string{"无印章文本"})
	r := tr.Result()
	if r.HasSeal {
		t.Fatalf("HasSeal should be false without seal detection, got %v", r.HasSeal)
	}
	if len(r.SealText) != 0 {
		t.Fatalf("SealText should be empty, got %v", r.SealText)
	}
}

func TestConfTrackerSealDetectedWithText(t *testing.T) {
	tr := &ConfTracker{}
	tr.MarkSealDetected()
	tr.AddSeal([]string{"财务专用章"})
	r := tr.Result()
	if !r.HasSeal {
		t.Fatalf("HasSeal should be true, got %v", r.HasSeal)
	}
	if len(r.SealText) != 1 || r.SealText[0] != "财务专用章" {
		t.Fatalf("SealText = %v, want [财务专用章]", r.SealText)
	}
}

func TestParseDocumentXMLTextOnly(t *testing.T) {
	xml := `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>
<w:document xmlns:w="http://schemas.openxmlformats.org/wordprocessingml/2006/main">
  <w:body>
    <w:p><w:r><w:t>第一段</w:t></w:r></w:p>
    <w:p><w:r><w:t>第二段</w:t></w:r></w:p>
  </w:body>
</w:document>`

	segs, err := ParseDocumentXML(strings.NewReader(xml))
	if err != nil {
		t.Fatalf("ParseDocumentXML: %v", err)
	}

	want := []DocxSegment{
		{Text: "第一段"},
		{Text: "第二段"},
	}
	assertSegments(t, segs, want)
}

func TestParseDocumentXMLImageOnly(t *testing.T) {
	xml := `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>
<w:document xmlns:w="http://schemas.openxmlformats.org/wordprocessingml/2006/main"
  xmlns:a="http://schemas.openxmlformats.org/drawingml/2006/main"
  xmlns:r="http://schemas.openxmlformats.org/officeDocument/2006/relationships">
  <w:body>
    <w:p>
      <w:r>
        <w:drawing>
          <a:blip r:embed="rId4"/>
        </w:drawing>
      </w:r>
    </w:p>
  </w:body>
</w:document>`

	segs, err := ParseDocumentXML(strings.NewReader(xml))
	if err != nil {
		t.Fatalf("ParseDocumentXML: %v", err)
	}

	want := []DocxSegment{
		{Image: "rId4"},
	}
	assertSegments(t, segs, want)
}

func TestParseDocumentXMLMixedOrder(t *testing.T) {
	// A paragraph of text, then an image, then more text — document order must
	// be preserved.
	xml := `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>
<w:document xmlns:w="http://schemas.openxmlformats.org/wordprocessingml/2006/main"
  xmlns:a="http://schemas.openxmlformats.org/drawingml/2006/main"
  xmlns:r="http://schemas.openxmlformats.org/officeDocument/2006/relationships">
  <w:body>
    <w:p><w:r><w:t>前文</w:t></w:r></w:p>
    <w:p><w:r><w:drawing><a:blip r:embed="rId7"/></w:drawing></w:r></w:p>
    <w:p><w:r><w:t>后文</w:t></w:r></w:p>
  </w:body>
</w:document>`

	segs, err := ParseDocumentXML(strings.NewReader(xml))
	if err != nil {
		t.Fatalf("ParseDocumentXML: %v", err)
	}

	want := []DocxSegment{
		{Text: "前文"},
		{Image: "rId7"},
		{Text: "后文"},
	}
	assertSegments(t, segs, want)
}

func TestParseDocumentXMLMultipleRuns(t *testing.T) {
	// Multiple <w:t> runs within one paragraph are concatenated in order.
	xml := `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>
<w:document xmlns:w="http://schemas.openxmlformats.org/wordprocessingml/2006/main">
  <w:body>
    <w:p>
      <w:r><w:t>甲</w:t></w:r>
      <w:r><w:t>乙</w:t></w:r>
      <w:r><w:t>丙</w:t></w:r>
    </w:p>
  </w:body>
</w:document>`

	segs, err := ParseDocumentXML(strings.NewReader(xml))
	if err != nil {
		t.Fatalf("ParseDocumentXML: %v", err)
	}

	want := []DocxSegment{
		{Text: "甲乙丙"},
	}
	assertSegments(t, segs, want)
}

func TestParseDocumentXMLMultipleImagesInOneParagraph(t *testing.T) {
	// Two images in the same paragraph must both be emitted, in document order.
	xml := `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>
<w:document xmlns:w="http://schemas.openxmlformats.org/wordprocessingml/2006/main"
  xmlns:a="http://schemas.openxmlformats.org/drawingml/2006/main"
  xmlns:r="http://schemas.openxmlformats.org/officeDocument/2006/relationships">
  <w:body>
    <w:p>
      <w:r><w:drawing><a:blip r:embed="rId2"/></w:drawing></w:r>
      <w:r><w:drawing><a:blip r:embed="rId3"/></w:drawing></w:r>
    </w:p>
  </w:body>
</w:document>`

	segs, err := ParseDocumentXML(strings.NewReader(xml))
	if err != nil {
		t.Fatalf("ParseDocumentXML: %v", err)
	}

	want := []DocxSegment{
		{Image: "rId2"},
		{Image: "rId3"},
	}
	assertSegments(t, segs, want)
}

func TestParseDocumentXMLLineBreak(t *testing.T) {
	// <w:br/> inside a run becomes a newline.
	xml := `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>
<w:document xmlns:w="http://schemas.openxmlformats.org/wordprocessingml/2006/main">
  <w:body>
    <w:p>
      <w:r><w:t>第一行</w:t><w:br/><w:t>第二行</w:t></w:r>
    </w:p>
  </w:body>
</w:document>`

	segs, err := ParseDocumentXML(strings.NewReader(xml))
	if err != nil {
		t.Fatalf("ParseDocumentXML: %v", err)
	}

	want := []DocxSegment{
		{Text: "第一行\n第二行"},
	}
	assertSegments(t, segs, want)
}

func TestParseDocumentXMLVMLImage(t *testing.T) {
	// Legacy VML <w:pict><v:imagedata r:id="..."/> image references must be
	// detected the same as DrawingML <a:blip>. This is the format produced by
	// some converters that save OOXML with VML pictures (e.g. .docx files that
	// embed full-page scanned images via <w:pict>).
	xml := `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>
<w:document xmlns:w="http://schemas.openxmlformats.org/wordprocessingml/2006/main"
  xmlns:v="urn:schemas-microsoft-com:vml"
  xmlns:r="http://schemas.openxmlformats.org/officeDocument/2006/relationships">
  <w:body>
    <w:p>
      <w:r><w:pict><v:shape id="_x0000_i1025" type="#_x0000_t75"><v:imagedata r:id="rId3" o:title=""/></v:shape></w:pict></w:r>
    </w:p>
  </w:body>
</w:document>`

	segs, err := ParseDocumentXML(strings.NewReader(xml))
	if err != nil {
		t.Fatalf("ParseDocumentXML: %v", err)
	}

	want := []DocxSegment{
		{Image: "rId3"},
	}
	assertSegments(t, segs, want)
}

func TestParseDocumentXMLVMLImagesInDocumentOrder(t *testing.T) {
	// Text paragraph, then a VML image, then more text — order preserved.
	xml := `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>
<w:document xmlns:w="http://schemas.openxmlformats.org/wordprocessingml/2006/main"
  xmlns:v="urn:schemas-microsoft-com:vml"
  xmlns:r="http://schemas.openxmlformats.org/officeDocument/2006/relationships">
  <w:body>
    <w:p><w:r><w:t>前文</w:t></w:r></w:p>
    <w:p><w:r><w:pict><v:imagedata r:id="rId3"/></w:pict></w:r></w:p>
    <w:p><w:r><w:t>后文</w:t></w:r></w:p>
  </w:body>
</w:document>`

	segs, err := ParseDocumentXML(strings.NewReader(xml))
	if err != nil {
		t.Fatalf("ParseDocumentXML: %v", err)
	}

	want := []DocxSegment{
		{Text: "前文"},
		{Image: "rId3"},
		{Text: "后文"},
	}
	assertSegments(t, segs, want)
}

func TestParseDocumentXMLVMLImageOfficeRelid(t *testing.T) {
	// Older Word versions use o:relid instead of r:id for VML image references.
	xml := `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>
<w:document xmlns:w="http://schemas.openxmlformats.org/wordprocessingml/2006/main"
  xmlns:v="urn:schemas-microsoft-com:vml"
  xmlns:o="urn:schemas-microsoft-com:office:office"
  xmlns:r="http://schemas.openxmlformats.org/officeDocument/2006/relationships">
  <w:body>
    <w:p>
      <w:r><w:pict><v:imagedata o:relid="rId2"/></w:pict></w:r>
    </w:p>
  </w:body>
</w:document>`

	segs, err := ParseDocumentXML(strings.NewReader(xml))
	if err != nil {
		t.Fatalf("ParseDocumentXML: %v", err)
	}

	want := []DocxSegment{
		{Image: "rId2"},
	}
	assertSegments(t, segs, want)
}

func TestParseDocumentXMLVMLImageSrc(t *testing.T) {
	// VML <v:imagedata src="media/image1.png"> — direct path, no relationship id.
	xml := `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>
<w:document xmlns:w="http://schemas.openxmlformats.org/wordprocessingml/2006/main"
  xmlns:v="urn:schemas-microsoft-com:vml"
  xmlns:r="http://schemas.openxmlformats.org/officeDocument/2006/relationships">
  <w:body>
    <w:p>
      <w:r><w:pict><v:imagedata src="media/image5.png"/></w:pict></w:r>
    </w:p>
  </w:body>
</w:document>`

	segs, err := ParseDocumentXML(strings.NewReader(xml))
	if err != nil {
		t.Fatalf("ParseDocumentXML: %v", err)
	}

	// src="media/image5.png" is resolved to "word/media/image5.png" via
	// vmlSrcToPackagePath, which calls resolveRelsTarget.
	want := []DocxSegment{
		{Image: "word/media/image5.png"},
	}
	assertSegments(t, segs, want)
}

func TestRelsPathForPart(t *testing.T) {
	tests := []struct{ part, want string }{
		{"word/document.xml", "word/_rels/document.xml.rels"},
		{"word/header1.xml", "word/_rels/header1.xml.rels"},
		{"word/footer2.xml", "word/_rels/footer2.xml.rels"},
		{"word/footnotes.xml", "word/_rels/footnotes.xml.rels"},
		{"word/endnotes.xml", "word/_rels/endnotes.xml.rels"},
	}
	for _, tc := range tests {
		got := relsPathForPart(tc.part)
		if got != tc.want {
			t.Errorf("relsPathForPart(%q) = %q, want %q", tc.part, got, tc.want)
		}
	}
}

func TestResolveImageRef(t *testing.T) {
	relTargets := map[string]string{
		"rId3": "word/media/image3.png",
	}

	// rId lookup.
	path, ok := resolveImageRef("rId3", "word/document.xml", relTargets)
	if !ok || path != "word/media/image3.png" {
		t.Fatalf("resolveImageRef(rId3) = (%q, %v)", path, ok)
	}

	// VML src: bare relative path.
	path, ok = resolveImageRef("word/media/image5.png", "word/document.xml", relTargets)
	if !ok || path != "word/media/image5.png" {
		t.Fatalf("resolveImageRef(src) = (%q, %v)", path, ok)
	}

	// Unknown rId without path fallback.
	path, ok = resolveImageRef("rId99", "word/document.xml", relTargets)
	if ok {
		t.Fatalf("resolveImageRef(unknown) should not be ok, got %q", path)
	}
}

func TestResolveRelsTargetRelative(t *testing.T) {
	tests := []struct{ target, partDir, want string }{
		{"media/image1.png", "word", "word/media/image1.png"},
		{"/word/media/image1.png", "word", "word/media/image1.png"},
		{"image1.png", "media", "media/image1.png"},
	}
	for _, tc := range tests {
		got := resolveRelsTargetRelative(tc.target, tc.partDir)
		if got != tc.want {
			t.Errorf("resolveRelsTargetRelative(%q, %q) = %q, want %q", tc.target, tc.partDir, got, tc.want)
		}
	}
}

func TestParseDocumentXMLTabAndCR(t *testing.T) {
	xml := `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>
<w:document xmlns:w="http://schemas.openxmlformats.org/wordprocessingml/2006/main">
  <w:body>
    <w:p>
      <w:r><w:t>列1</w:t><w:tab/><w:t>列2</w:t><w:cr/><w:t>列2续</w:t></w:r>
    </w:p>
  </w:body>
</w:document>`

	segs, err := ParseDocumentXML(strings.NewReader(xml))
	if err != nil {
		t.Fatalf("ParseDocumentXML: %v", err)
	}

	want := []DocxSegment{
		{Text: "列1\t列2\n列2续"},
	}
	assertSegments(t, segs, want)
}

func TestParseDocumentXMLSymAndHyphens(t *testing.T) {
	xml := `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>
<w:document xmlns:w="http://schemas.openxmlformats.org/wordprocessingml/2006/main">
  <w:body>
    <w:p>
      <w:r><w:t>A</w:t><w:noBreakHyphen/><w:t>B</w:t><w:softHyphen/><w:t>C</w:t><w:sym w:char="●"/><w:t>D</w:t></w:r>
    </w:p>
  </w:body>
</w:document>`

	segs, err := ParseDocumentXML(strings.NewReader(xml))
	if err != nil {
		t.Fatalf("ParseDocumentXML: %v", err)
	}

	want := []DocxSegment{
		{Text: "A-B­C●D"},
	}
	assertSegments(t, segs, want)
}

func TestParseDocumentXMLTextBox(t *testing.T) {
	// Text inside <w:txbxContent> is nested inside a paragraph but is
	// semantically a separate flow. ParseDocumentXML descends into it.
	xml := `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>
<w:document xmlns:w="http://schemas.openxmlformats.org/wordprocessingml/2006/main"
  xmlns:mc="http://schemas.openxmlformats.org/markup-compatibility/2006">
  <w:body>
    <w:p><w:r><w:t>正文前</w:t></w:r></w:p>
    <w:p>
      <w:r>
        <mc:AlternateContent>
          <mc:Fallback>
            <w:pict>
              <v:shapetype xmlns:v="urn:schemas-microsoft-com:vml"><v:path o:connecttype="none" xmlns:o="urn:schemas-microsoft-com:office:office"/></v:shapetype>
              <v:shape xmlns:v="urn:schemas-microsoft-com:vml" style="position:absolute">
                <v:textbox>
                  <w:txbxContent>
                    <w:p><w:r><w:t>文本框中的文字</w:t></w:r></w:p>
                    <w:p><w:r><w:t>第二行文本</w:t></w:r></w:p>
                  </w:txbxContent>
                </v:textbox>
              </v:shape>
            </w:pict>
          </mc:Fallback>
        </mc:AlternateContent>
      </w:r>
    </w:p>
    <w:p><w:r><w:t>正文后</w:t></w:r></w:p>
  </w:body>
</w:document>`

	segs, err := ParseDocumentXML(strings.NewReader(xml))
	if err != nil {
		t.Fatalf("ParseDocumentXML: %v", err)
	}

	want := []DocxSegment{
		{Text: "正文前"},
		{Text: "文本框中的文字"},
		{Text: "第二行文本"},
		{Text: "正文后"},
	}
	assertSegments(t, segs, want)
}

func TestParseDocumentXMLTableText(t *testing.T) {
	xml := `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>
<w:document xmlns:w="http://schemas.openxmlformats.org/wordprocessingml/2006/main">
  <w:body>
    <w:p><w:r><w:t>表格前</w:t></w:r></w:p>
    <w:tbl>
      <w:tr>
        <w:tc>
          <w:p><w:r><w:t>A1</w:t></w:r></w:p>
          <w:p><w:r><w:t>A1-续</w:t></w:r></w:p>
        </w:tc>
        <w:tc>
          <w:p><w:r><w:t>B1</w:t></w:r></w:p>
        </w:tc>
      </w:tr>
      <w:tr>
        <w:tc><w:p><w:r><w:t>A2</w:t></w:r></w:p></w:tc>
        <w:tc><w:p><w:r><w:t>B2</w:t></w:r></w:p></w:tc>
      </w:tr>
    </w:tbl>
    <w:p><w:r><w:t>表格后</w:t></w:r></w:p>
  </w:body>
</w:document>`

	segs, err := ParseDocumentXML(strings.NewReader(xml))
	if err != nil {
		t.Fatalf("ParseDocumentXML: %v", err)
	}

	want := []DocxSegment{
		{Text: "表格前"},
		{Text: "A1"},
		{Text: "A1-续"},
		{Text: "B1"},
		{Text: "A2"},
		{Text: "B2"},
		{Text: "表格后"},
	}
	assertSegments(t, segs, want)
}

func TestParseDocumentXMLRecursiveTextboxInTable(t *testing.T) {
	// A text box inside a table cell — recursion works.
	xml := `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>
<w:document xmlns:w="http://schemas.openxmlformats.org/wordprocessingml/2006/main"
  xmlns:mc="http://schemas.openxmlformats.org/markup-compatibility/2006">
  <w:body>
    <w:p><w:r><w:t>前</w:t></w:r></w:p>
    <w:tbl>
      <w:tr>
        <w:tc>
          <w:p>
            <w:r>
              <mc:AlternateContent>
                <mc:Fallback>
                  <w:pict>
                    <v:shape xmlns:v="urn:schemas-microsoft-com:vml">
                      <v:textbox>
                        <w:txbxContent>
                          <w:p><w:r><w:t>单元格内文本框</w:t></w:r></w:p>
                        </w:txbxContent>
                      </v:textbox>
                    </v:shape>
                  </w:pict>
                </mc:Fallback>
              </mc:AlternateContent>
            </w:r>
          </w:p>
        </w:tc>
      </w:tr>
    </w:tbl>
    <w:p><w:r><w:t>后</w:t></w:r></w:p>
  </w:body>
</w:document>`

	segs, err := ParseDocumentXML(strings.NewReader(xml))
	if err != nil {
		t.Fatalf("ParseDocumentXML: %v", err)
	}

	want := []DocxSegment{
		{Text: "前"},
		{Text: "单元格内文本框"},
		{Text: "后"},
	}
	assertSegments(t, segs, want)
}

func TestParseDocumentXMLImageInTable(t *testing.T) {
	xml := `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>
<w:document xmlns:w="http://schemas.openxmlformats.org/wordprocessingml/2006/main"
  xmlns:a="http://schemas.openxmlformats.org/drawingml/2006/main"
  xmlns:r="http://schemas.openxmlformats.org/officeDocument/2006/relationships">
  <w:body>
    <w:tbl>
      <w:tr>
        <w:tc>
          <w:p>
            <w:r><w:drawing><a:blip r:embed="rId_img"/></w:drawing></w:r>
          </w:p>
        </w:tc>
      </w:tr>
    </w:tbl>
  </w:body>
</w:document>`

	segs, err := ParseDocumentXML(strings.NewReader(xml))
	if err != nil {
		t.Fatalf("ParseDocumentXML: %v", err)
	}

	want := []DocxSegment{
		{Image: "rId_img"},
	}
	assertSegments(t, segs, want)
}

func TestParseDocumentXMLVMLGroupNestedImage(t *testing.T) {
	// VML <v:group> can contain nested <v:shape> elements, each with its own
	// <v:imagedata>. The streaming parser must capture images at any nesting
	// depth inside the paragraph.
	xml := `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>
<w:document xmlns:w="http://schemas.openxmlformats.org/wordprocessingml/2006/main"
  xmlns:v="urn:schemas-microsoft-com:vml"
  xmlns:r="http://schemas.openxmlformats.org/officeDocument/2006/relationships">
  <w:body>
    <w:p>
      <w:r><w:pict>
        <v:group id="_x0000_s1026" style="width:100pt;height:100pt">
          <v:shape id="_x0000_i1027" type="#_x0000_t75">
            <v:imagedata r:id="rIdA"/>
          </v:shape>
          <v:shape id="_x0000_i1028" type="#_x0000_t75">
            <v:imagedata r:id="rIdB"/>
          </v:shape>
        </v:group>
      </w:pict></w:r>
    </w:p>
  </w:body>
</w:document>`

	segs, err := ParseDocumentXML(strings.NewReader(xml))
	if err != nil {
		t.Fatalf("ParseDocumentXML: %v", err)
	}

	want := []DocxSegment{
		{Image: "rIdA"},
		{Image: "rIdB"},
	}
	assertSegments(t, segs, want)
}

func TestParseDocumentXMLDrawingMLTextBox(t *testing.T) {
	// The DrawingML form of a text box still carries its text in <w:txbxContent>,
	// so it must be extracted the same as the VML form.
	xml := `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>
<w:document xmlns:w="http://schemas.openxmlformats.org/wordprocessingml/2006/main"
  xmlns:wp="http://schemas.openxmlformats.org/drawingml/2006/wordprocessingDrawing"
  xmlns:a="http://schemas.openxmlformats.org/drawingml/2006/main">
  <w:body>
    <w:p><w:r><w:t>正文</w:t></w:r></w:p>
    <w:p>
      <w:r>
        <w:drawing>
          <wp:anchor>
            <a:graphic><a:graphicData>
              <wps:txbx xmlns:wps="http://schemas.microsoft.com/office/word/2010/wordprocessingShape">
                <w:txbxContent>
                  <w:p><w:r><w:t>绘图文本框文字</w:t></w:r></w:p>
                </w:txbxContent>
              </wps:txbx>
            </a:graphicData></a:graphic>
          </wp:anchor>
        </w:drawing>
      </w:r>
    </w:p>
  </w:body>
</w:document>`

	segs, err := ParseDocumentXML(strings.NewReader(xml))
	if err != nil {
		t.Fatalf("ParseDocumentXML: %v", err)
	}

	want := []DocxSegment{
		{Text: "正文"},
		{Text: "绘图文本框文字"},
	}
	assertSegments(t, segs, want)
}

func assertSegments(t *testing.T, got, want []DocxSegment) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("segment count = %d, want %d:\n got: %+v\nwant: %+v", len(got), len(want), got, want)
	}
	for i := range got {
		if got[i] != want[i] {
			t.Errorf("segment[%d] = %+v, want %+v", i, got[i], want[i])
		}
	}
}
