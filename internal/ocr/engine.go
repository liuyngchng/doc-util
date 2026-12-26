//go:build !noocr

package ocr

import (
	"fmt"
	"image"
	"image/color"
	"math"
	"os"
	"path/filepath"
	"strings"
)

// Engine runs PaddleOCR detection + recognition on page images.
type Engine struct {
	detSession    *ORTSession
	recSession    *ORTSession
	characterList []string
	detConfig     PaddleOCRConfig
}

// PaddleOCRConfig holds runtime parameters for the OCR pipeline.
type PaddleOCRConfig struct {
	DetLimitSideLen  int
	DetLimitType     string
	DetMaxSideLimit  int
	DetThresh        float64
	DetBoxThresh     float64
	DetUnclipRatio   float64
	DetMaxCandidates int
	DetUseDilation   bool
	RecScoreThresh   float32
}

// DefaultConfig returns PaddleOCR defaults (tuned for PP-OCRv6).
// DetResizeForTest is empty (null) in PP-OCRv6 inference.yml, which PaddleOCR
// resolves to limit_side_len=736, limit_type="min".
func DefaultConfig() PaddleOCRConfig {
	return PaddleOCRConfig{
		DetLimitSideLen:  736,
		DetLimitType:     "min",
		DetMaxSideLimit:  4000,
		DetThresh:        0.2,
		DetBoxThresh:     0.45,
		DetUnclipRatio:   1.4,
		DetMaxCandidates: 3000,
		DetUseDilation:   false,
		RecScoreThresh:   0.0,
	}
}

// NewEngine loads the detection and recognition models from the models directory.
func NewEngine(modelsDir string) (*Engine, error) {
	return NewEngineWithConfig(modelsDir, DefaultConfig())
}

// NewEngineWithConfig creates an engine with explicit config.
func NewEngineWithConfig(modelsDir string, cfg PaddleOCRConfig) (*Engine, error) {
	detPath := filepath.Join(modelsDir, "det", "inference.onnx")
	recPath := filepath.Join(modelsDir, "rec", "inference.onnx")
	ymlPath := filepath.Join(modelsDir, "rec", "inference.yml")

	// Load model config (character list)
	mcfg, err := ParseModelConfig(ymlPath)
	if err != nil {
		return nil, fmt.Errorf("parse model config: %w", err)
	}

	// Load detection model
	detBytes, err := ReadModelBytes(detPath)
	if err != nil {
		return nil, fmt.Errorf("read det model: %w", err)
	}
	detSession, err := NewORTSession(detBytes, "x")
	if err != nil {
		return nil, fmt.Errorf("load det model: %w", err)
	}

	// Load recognition model
	recBytes, err := ReadModelBytes(recPath)
	if err != nil {
		detSession.Release()
		return nil, fmt.Errorf("read rec model: %w", err)
	}
	recSession, err := NewORTSession(recBytes, "x")
	if err != nil {
		detSession.Release()
		return nil, fmt.Errorf("load rec model: %w", err)
	}

	return &Engine{
		detSession:    detSession,
		recSession:    recSession,
		characterList: mcfg.CharacterList,
		detConfig:     cfg,
	}, nil
}

// Release frees all resources.
func (e *Engine) Release() {
	if e.detSession != nil {
		e.detSession.Release()
	}
	if e.recSession != nil {
		e.recSession.Release()
	}
}

// Recognize runs the full OCR pipeline on a page image (RGBA) and returns
// recognized text lines (without bounding boxes).
func (e *Engine) Recognize(img *Mat) (*PageText, error) {
	lines, err := e.RecognizeWithBoxes(img)
	if err != nil {
		return nil, err
	}

	var textLines []TextLine
	for _, l := range lines {
		textLines = append(textLines, TextLine{Text: l.Text, Confidence: l.Confidence})
	}
	return &PageText{Lines: textLines}, nil
}

// RecognizeRegion runs recognition on a pre-detected region (e.g. a seal box),
// skipping the detection step. The box is in original image coordinates.
func (e *Engine) RecognizeRegion(img *Mat, box OCRBox) ([]TextLine, error) {
	crop := cropBox(img, box)
	if crop == nil {
		return nil, nil
	}
	defer crop.Release()

	recResult, err := RecPreprocessBatch([]*Mat{crop})
	if err != nil {
		return nil, fmt.Errorf("rec preprocess: %w", err)
	}

	recOut, recShape, err := e.recSession.Run(recResult.TensorData, recResult.Shape)
	if err != nil {
		return nil, fmt.Errorf("rec inference: %w", err)
	}

	decoded := CTCDecode(recOut, recShape, e.characterList)
	var lines []TextLine
	for _, line := range decoded {
		if line.Confidence >= e.detConfig.RecScoreThresh {
			lines = append(lines, line)
		}
	}
	return lines, nil
}

// RecognizeWithBoxes runs the full OCR pipeline and returns each recognized
// line paired with its detected bounding box (in original image pixels).
func (e *Engine) RecognizeWithBoxes(img *Mat) ([]TextLineWithBox, error) {
	// 1. Detection
	detResult, err := DetPreprocess(
		img,
		e.detConfig.DetLimitSideLen,
		e.detConfig.DetLimitType,
		e.detConfig.DetMaxSideLimit,
	)
	if err != nil {
		return nil, fmt.Errorf("det preprocess: %w", err)
	}

	detOut, detShape, err := e.detSession.Run(detResult.TensorData, detResult.Shape)
	if err != nil {
		return nil, fmt.Errorf("det inference: %w", err)
	}

	// 2. DB postprocess
	post := DBPostProcessor{
		Thresh:        e.detConfig.DetThresh,
		BoxThresh:     e.detConfig.DetBoxThresh,
		UnclipRatio:   e.detConfig.DetUnclipRatio,
		MaxCandidates: e.detConfig.DetMaxCandidates,
		UseDilation:   e.detConfig.DetUseDilation,
	}
	boxes, err := post.Process(detOut, detShape, detResult.OriginalW, detResult.OriginalH)
	if err != nil {
		return nil, fmt.Errorf("det postprocess: %w", err)
	}

	if len(boxes) == 0 {
		return nil, nil
	}

	// 3. Sort boxes
	sortedBoxes := SortBoxesInReadingOrder(boxes)

	// 4. Crop and recognize
	var allLines []TextLineWithBox
	for _, box := range sortedBoxes {
		crop := cropBox(img, box)
		if crop == nil {
			continue
		}

		recResult, err := RecPreprocessBatch([]*Mat{crop})
		if err != nil {
			crop.Release()
			return nil, fmt.Errorf("rec preprocess: %w", err)
		}
		crop.Release()

		recOut, recShape, err := e.recSession.Run(recResult.TensorData, recResult.Shape)
		if err != nil {
			return nil, fmt.Errorf("rec inference: %w", err)
		}

		lines := CTCDecode(recOut, recShape, e.characterList)
		for _, line := range lines {
			if line.Confidence >= e.detConfig.RecScoreThresh {
				allLines = append(allLines, TextLineWithBox{
					Text:       line.Text,
					Confidence: line.Confidence,
					Box:        box,
				})
			}
		}
	}

	return allLines, nil
}

// SealDetector detects seal/stamp regions in a page image using the
// PP-OCRv4 seal detection model (DB algorithm).  The output boxes are
// coordinates in the original image.
type SealDetector struct {
	session   *ORTSession
	config    SealConfig
}

// SealConfig holds runtime parameters for the seal detection model.
type SealConfig struct {
	ResizeLong    int
	Thresh        float64
	BoxThresh     float64
	UnclipRatio   float64
	MaxCandidates int
}

// DefaultSealConfig returns the PP-OCRv4 seal detection defaults
// (PP-OCRv4_mobile_seal_det inference.yml).
func DefaultSealConfig() SealConfig {
	return SealConfig{
		ResizeLong:    736,
		Thresh:        0.2,
		BoxThresh:     0.6,
		UnclipRatio:   0.5,
		MaxCandidates: 1000,
	}
}

// NewSealDetector loads the seal detection model from the given ONNX path.
func NewSealDetector(modelPath string) (*SealDetector, error) {
	return NewSealDetectorWithConfig(modelPath, DefaultSealConfig())
}

// NewSealDetectorWithConfig creates a seal detector with explicit config.
func NewSealDetectorWithConfig(modelPath string, cfg SealConfig) (*SealDetector, error) {
	detBytes, err := os.ReadFile(modelPath)
	if err != nil {
		return nil, fmt.Errorf("read seal det model: %w", err)
	}
	session, err := NewORTSession(detBytes, "x")
	if err != nil {
		return nil, fmt.Errorf("load seal det model: %w", err)
	}
	return &SealDetector{session: session, config: cfg}, nil
}

// Release frees the underlying ONNX session.
func (s *SealDetector) Release() {
	if s.session != nil {
		s.session.Release()
	}
}

// Detect runs seal detection on a page image and returns detected seal regions
// (bounding boxes in original image pixels).
func (s *SealDetector) Detect(img *Mat) ([]OCRBox, error) {
	return s.detect(img, s.config.BoxThresh)
}

// detect runs seal detection with the given box_score threshold.
func (s *SealDetector) detect(img *Mat, boxThresh float64) ([]OCRBox, error) {
	pre, err := DetPreprocessSeal(img, s.config.ResizeLong)
	if err != nil {
		return nil, fmt.Errorf("seal det preprocess: %w", err)
	}

	detOut, detShape, err := s.session.Run(pre.TensorData, pre.Shape)
	if err != nil {
		return nil, fmt.Errorf("seal det inference: %w", err)
	}

	post := DBPostProcessor{
		Thresh:        s.config.Thresh,
		BoxThresh:     boxThresh,
		UnclipRatio:   s.config.UnclipRatio,
		MaxCandidates: s.config.MaxCandidates,
		UseDilation:   false,
	}
	boxes, err := post.Process(detOut, detShape, pre.OriginalW, pre.OriginalH)
	if err != nil {
		return nil, fmt.Errorf("seal det postprocess: %w", err)
	}
	return boxes, nil
}

// DetectSealText performs two-stage seal text detection. First it locates seal
// regions on the full image; then, for each region, it crops it out (with a
// small margin) and re-runs detection to separate individual text segments
// (e.g. the horizontal centre text, curved arc text). Boxes are returned in
// the original image's coordinates. The bool reports whether at least one seal
// region was located, regardless of whether any text segment was separated.
func (s *SealDetector) DetectSealText(img *Mat) ([]OCRBox, bool, error) {
	regions, err := s.Detect(img)
	if err != nil {
		return nil, false, err
	}
	if len(regions) == 0 {
		return nil, false, nil
	}

	const margin = 20.0
	var out []OCRBox
	for _, region := range regions {
		minX, minY, maxX, maxY := boxBounds(region)
		x0 := clampFloat(minX-margin, 0, float64(img.Cols()-1))
		y0 := clampFloat(minY-margin, 0, float64(img.Rows()-1))
		x1 := clampFloat(maxX+margin, 0, float64(img.Cols()-1))
		y1 := clampFloat(maxY+margin, 0, float64(img.Rows()-1))

		// Axis-aligned crop of the seal region. cropBox is used because a
		// near-square seal region does not trigger its vertical-rotation
		// branch, so it behaves as a plain crop.
		crop := cropBox(img, OCRBox{Points: [4]PointF{
			{x0, y0}, {x1, y0}, {x1, y1}, {x0, y1},
		}})
		if crop == nil {
			continue
		}
		subBoxes, err := s.detect(crop, s.config.BoxThresh)
		crop.Release()
		if err != nil {
			continue
		}
		for _, sb := range subBoxes {
			out = append(out, OCRBox{Points: [4]PointF{
				{sb.Points[0].X + x0, sb.Points[0].Y + y0},
				{sb.Points[1].X + x0, sb.Points[1].Y + y0},
				{sb.Points[2].X + x0, sb.Points[2].Y + y0},
				{sb.Points[3].X + x0, sb.Points[3].Y + y0},
			}})
		}
	}
	return out, true, nil
}

// DetectSealRegions returns the first-stage seal region boxes (the whole seal)
// in original image coordinates, without the second-stage text separation.
func (s *SealDetector) DetectSealRegions(img *Mat) ([]OCRBox, error) {
	return s.Detect(img)
}

// boxBounds returns the axis-aligned bounding box of an OCRBox.
func boxBounds(box OCRBox) (minX, minY, maxX, maxY float64) {
	minX, minY = box.Points[0].X, box.Points[0].Y
	maxX, maxY = minX, minY
	for _, p := range box.Points[1:] {
		if p.X < minX {
			minX = p.X
		}
		if p.X > maxX {
			maxX = p.X
		}
		if p.Y < minY {
			minY = p.Y
		}
		if p.Y > maxY {
			maxY = p.Y
		}
	}
	return minX, minY, maxX, maxY
}

// RecognizeSealArc polar-unwraps the circular text ring of a seal and runs the
// recognition model on it. img is the full page image (RGBA); region is the
// detected seal box. It fits the seal circle from red border pixels, unwraps
// the ring band into a horizontal strip (red text → black on white), and
// recognises it. Returns the cleaned arc text (possibly empty).
func (s *SealDetector) RecognizeSealArc(img *image.RGBA, region OCRBox, rec *Engine) string {
	if img == nil || rec == nil {
		return ""
	}

	minX, minY, maxX, maxY := boxBounds(region)
	// Work on a margin-expanded crop so the seal's full circle is inside (the
	// detection box can clip the seal's top/edges).
	const m = 80
	cropRect := image.Rect(int(minX)-m, int(minY)-m, int(maxX)+m, int(maxY)+m)
	cropRect = cropRect.Intersect(img.Bounds())
	if cropRect.Dx() < 10 || cropRect.Dy() < 10 {
		return ""
	}

	// 1. Fit circle center/radius from red border pixels within the crop.
	cx, cy, rOut := fitRedCircle(img, cropRect)
	if rOut <= 0 {
		return ""
	}

	// 2. Unwrap the text ring. The circular text sits in the band roughly
	//    [0.57*rOut, 0.90*rOut] (from the red-seal geometry analysis); keep
	//    character tops (outer edge) intact by sampling slightly beyond rOut.
	rIn := 0.57 * rOut
	rOutU := 0.90 * rOut
	outH := 48
	// Circular seal text typically spans ~65% of the ring; unwrap only that
	// sweep so the text does not wrap around and duplicate at the seam, and the
	// outer border ring / star centre are not sampled.
	const sweepFrac = 0.65
	sweep := sweepFrac * 2 * math.Pi
	outW := int(sweepFrac * 2 * math.Pi * rOutU)
	if outW < 32 {
		outW = 32
	}

	// 3. Recognise the unwrapped strip. Circular seal text conventionally starts
	//    at the upper-left (~10 o'clock, i.e. 150° in image coords). A single
	//    fixed start avoids splitting a word at a seam and keeps character tops
	//    intact. Fall back to a small angle sweep if the fixed start is empty.
	best := ""
	bestConf := float32(0)
	for _, startDeg := range []float64{150, 0, 90, 210, 270, 330} {
		start := startDeg * math.Pi / 180
		unw := polarUnwrapRed(img, cx, cy, rIn, rOutU, start, sweep, outW, outH)
		if unw == nil {
			continue
		}
		mat := NewMatFromRGBA(unw)
		if mat == nil {
			continue
		}
		recResult, err := RecPreprocessBatch([]*Mat{mat})
		mat.Release()
		if err != nil {
			continue
		}
		recOut, recShape, err := rec.recSession.Run(recResult.TensorData, recResult.Shape)
		if err != nil {
			continue
		}
		decoded := CTCDecode(recOut, recShape, rec.characterList)
		if len(decoded) == 0 {
			continue
		}
		txt := strings.TrimSpace(decoded[0].Text)
		conf := decoded[0].Confidence
		// Prefer the first (150°) non-empty result strongly; only replace it if
		// a later angle yields materially more CJK characters.
		if best == "" || len([]rune(txt)) > len([]rune(best))+1 {
			best = txt
			bestConf = conf
		} else if len([]rune(txt)) == len([]rune(best)) && conf > bestConf && startDeg == 150 {
			best = txt
			bestConf = conf
		}
	}
	return best
}

// cropBox crops a perspective-corrected region from the image for recognition.
func cropBox(src *Mat, box OCRBox) *Mat {
	// Recompute minAreaRect from the detected quad, matching QuadTextCrop.
	rectInput := make([]ContourPoint, 4)
	for i := 0; i < 4; i++ {
		rectInput[i] = ContourPoint{roundInt(box.Points[i].X), roundInt(box.Points[i].Y)}
	}
	boundingBox := MinAreaRect(rectInput)
	ordered := orderMinAreaRectPoints(boundingBox)

	widthTop := hypot(ordered[0].X-ordered[1].X, ordered[0].Y-ordered[1].Y)
	widthBottom := hypot(ordered[2].X-ordered[3].X, ordered[2].Y-ordered[3].Y)
	heightLeft := hypot(ordered[0].X-ordered[3].X, ordered[0].Y-ordered[3].Y)
	heightRight := hypot(ordered[1].X-ordered[2].X, ordered[1].Y-ordered[2].Y)

	dstW := maxInt(int(maxFloat64(widthTop, widthBottom)), 1)
	dstH := maxInt(int(maxFloat64(heightLeft, heightRight)), 1)

	srcPts := [4]PointF{ordered[0], ordered[1], ordered[2], ordered[3]}
	dstPts := [4]PointF{
		{X: 0, Y: 0},
		{X: float64(dstW), Y: 0},
		{X: float64(dstW), Y: float64(dstH)},
		{X: 0, Y: float64(dstH)},
	}

	transform := GetPerspectiveTransform(srcPts, dstPts)
	if transform == nil {
		return nil
	}
	defer transform.Release()

	dst := WarpPerspective(src, transform, dstW, dstH, BORDER_REPLICATE)
	if dst == nil {
		return nil
	}

	// Vertical crop rotation (matching QuadTextCrop)
	if float64(dst.Rows())/float64(dst.Cols()) >= 1.5 {
		rotated := Rotate90CCW(dst)
		dst.Release()
		return rotated
	}
	return dst
}

// isRedPixel reports whether an RGBA pixel is seal-red (red channel dominant).
func isRedPixel(r, g, b uint8) bool {
	ri, gi, bi := int(r), int(g), int(b)
	return ri > 120 && ri-(gi+bi)/2 > 40
}

// fitRedCircle fits the seal's outer circle from red border pixels inside the
// given crop rectangle. Returns the center (cx, cy in full-image coordinates)
// and outer radius rOut. Uses the Kasa least-squares circle fit.
func fitRedCircle(img *image.RGBA, crop image.Rectangle) (cx, cy, rOut float64) {
	// First-pass centroid of all red pixels.
	var sx, sy, sc float64
	for y := crop.Min.Y; y < crop.Max.Y; y++ {
		for x := crop.Min.X; x < crop.Max.X; x++ {
			c := img.RGBAAt(x, y)
			if isRedPixel(c.R, c.G, c.B) {
				sx += float64(x)
				sy += float64(y)
				sc++
			}
		}
	}
	if sc < 50 {
		return 0, 0, 0
	}
	cx0, cy0 := sx/sc, sy/sc

	// Refine using the outer border ring. The border ring radius is roughly
	// 0.55..0.75 of the seal box's half-diagonal, but more robustly we use the
	// actual distance from the first-pass centroid and select pixels in the
	// outer ~30% band. Using boxRadius directly (max/2) over-includes text and
	// centre pixels when the seal is not perfectly square, which biases the fit.
	boxRadius := 0.5 * float64(maxInt(crop.Dx(), crop.Dy()))
	ringInner := 0.55 * boxRadius
	ringOuter := 0.80 * boxRadius
	var xs, ys []float64
	for y := crop.Min.Y; y < crop.Max.Y; y++ {
		for x := crop.Min.X; x < crop.Max.X; x++ {
			c := img.RGBAAt(x, y)
			if !isRedPixel(c.R, c.G, c.B) {
				continue
			}
			d := math.Hypot(float64(x)-cx0, float64(y)-cy0)
			if d >= ringInner && d <= ringOuter {
				xs = append(xs, float64(x))
				ys = append(ys, float64(y))
			}
		}
	}
	if len(xs) < 30 {
		return 0, 0, 0
	}

	// Kasa circle fit.
	var mx, my float64
	for i := range xs {
		mx += xs[i]
		my += ys[i]
	}
	mx /= float64(len(xs))
	my /= float64(len(ys))
	var uu, vv, uv, uuu, uvv, vvv, vuu float64
	for i := range xs {
		u := xs[i] - mx
		v := ys[i] - my
		uu += u * u
		vv += v * v
		uv += u * v
		uuu += u * u * u
		uvv += u * v * v
		vvv += v * v * v
		vuu += v * u * u
	}
	denom := 2 * (uu*vv - uv*uv)
	if math.Abs(denom) < 1e-9 {
		return 0, 0, 0
	}
	uc := (vv*uuu + vv*uvv - uv*vvv - uv*vuu) / denom
	vc := (uu*vvv + uu*vuu - uv*uuu - uv*uvv) / denom
	cx = mx + uc
	cy = my + vc
	var rs float64
	for i := range xs {
		rs += math.Hypot(xs[i]-cx, ys[i]-cy)
	}
	rOut = rs / float64(len(xs))
	return cx, cy, rOut
}

// polarUnwrapRed samples an annular region (rIn..rOut around center) into a
// horizontal strip, extracting red text as black-on-white. x → angle
// (startTheta .. startTheta+sweep), y → radius (rOut at y=0, i.e. character
// tops/outer edge point up).
func polarUnwrapRed(img *image.RGBA, cx, cy, rIn, rOut, startTheta, sweep float64, outW, outH int) *image.RGBA {
	dst := image.NewRGBA(image.Rect(0, 0, outW, outH))
	b := img.Bounds()
	for y := 0; y < outH; y++ {
		r := rOut - (rOut-rIn)*float64(y)/float64(outH-1)
		for x := 0; x < outW; x++ {
			theta := startTheta + sweep*float64(x)/float64(outW-1)
			sx := cx + r*math.Cos(theta)
			sy := cy + r*math.Sin(theta)
			xi, yi := int(sx), int(sy)
			if xi < b.Min.X || xi >= b.Max.X || yi < b.Min.Y || yi >= b.Max.Y {
				dst.SetRGBA(x, y, color.RGBA{255, 255, 255, 255})
				continue
			}
			c := img.RGBAAt(xi, yi)
			if isRedPixel(c.R, c.G, c.B) {
				dst.SetRGBA(x, y, color.RGBA{0, 0, 0, 255}) // red text → black
			} else {
				dst.SetRGBA(x, y, color.RGBA{255, 255, 255, 255})
			}
		}
	}
	return dst
}
