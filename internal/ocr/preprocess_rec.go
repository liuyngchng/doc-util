//go:build !noocr

package ocr

import "math"

// RecPreprocessResult holds the preprocessed tensor for recognition.
type RecPreprocessResult struct {
	TensorData []float32
	Shape      []int64 // [N, 3, 48, maxW]
}

const (
	recFixedHeight = 48
	recMaxImgW     = 3200
)

// RecPreprocessBatch mirrors RecPreprocessor.preprocessBatch (Kotlin).
// Converts crops to fixed height 48, normalizes to [-1, 1] with x/127.5-1.
// Model expects BGR input (PaddleOCR standard: DecodeImage img_mode=BGR).
func RecPreprocessBatch(crops []*Mat) (*RecPreprocessResult, error) {
	// Step 1: resize to height=48 (keep BGR, no color conversion)
	var resizedMats []*Mat
	for _, crop := range crops {
		h := crop.Rows()
		w := crop.Cols()
		aspectRatio := 1.0
		if h > 0 {
			aspectRatio = float64(w) / float64(h)
		}
		newW := int(math.Ceil(float64(recFixedHeight) * aspectRatio))
		if newW > recMaxImgW {
			newW = recMaxImgW
		}
		if newW < 1 {
			newW = 1
		}
		dst := Resize(crop, newW, recFixedHeight, INTER_LINEAR)
		resizedMats = append(resizedMats, dst)
	}

	// Step 2: Convert to float
	maxW := 0
	var floatMats []*Mat
	for _, mat := range resizedMats {
		fm := ToFloat(mat)
		floatMats = append(floatMats, fm)
		if mat.Cols() > maxW {
			maxW = mat.Cols()
		}
		mat.Release()
	}
	resizedMats = nil

	// Step 3: Pad to maxW
	n := len(floatMats)
	for i, mat := range floatMats {
		if mat.Cols() < maxW {
			// Create padded mat - we need to build one manually
			// Since we don't have a pad function in the bridge, we create a larger mat
			// and use ROI copy... Actually this is complex. Let's handle it differently.
			// We'll just create zero-mat and copy via the available functions.
			// For now, we handle padding in Go by adjusting the tensor data directly.
			_ = i
		}
	}

	// Build tensor: [N, 3, 48, maxW]
	// For each sample, we pack as [B_plane, G_plane, R_plane] with padding.
	// Normalization (x/127.5 - 1) is done here in Go, because the C++ scalar
	// operators (operator-= on CV_32FC3) only apply to the first channel.
	channelSize := recFixedHeight * maxW
	tensorData := make([]float32, n*3*channelSize)

	for b := 0; b < n; b++ {
		mat := floatMats[b]
		matH := mat.Rows()  // should be 48
		matW := mat.Cols()

		ch0, ch1, ch2 := Split(mat)
		bufB := make([]float32, matH*matW)
		bufG := make([]float32, matH*matW)
		bufR := make([]float32, matH*matW)
		ch0.GetFloat(bufB)
		ch1.GetFloat(bufG)
		ch2.GetFloat(bufR)
		ch0.Release()
		ch1.Release()
		ch2.Release()

		// Copy with padding + normalize each channel: (x/127.5) - 1
		// (fill rest with -1, matching PaddleOCR's padding_im = -1.0 default)
		baseB := (b * 3) * channelSize
		baseG := (b*3 + 1) * channelSize
		baseR := (b*3 + 2) * channelSize

		for row := 0; row < recFixedHeight; row++ {
			for col := 0; col < maxW; col++ {
				idxFlat := row*maxW + col
				if col < matW && row < matH {
					srcIdx := row*matW + col
					tensorData[baseB+idxFlat] = bufB[srcIdx]/127.5 - 1.0
					tensorData[baseG+idxFlat] = bufG[srcIdx]/127.5 - 1.0
					tensorData[baseR+idxFlat] = bufR[srcIdx]/127.5 - 1.0
				} else {
					// Padding: PaddleOCR uses -1.0 for padded area (not 0)
					tensorData[baseB+idxFlat] = -1.0
					tensorData[baseG+idxFlat] = -1.0
					tensorData[baseR+idxFlat] = -1.0
				}
			}
		}
		mat.Release()
	}

	return &RecPreprocessResult{
		TensorData: tensorData,
		Shape:      []int64{int64(n), 3, int64(recFixedHeight), int64(maxW)},
	}, nil
}