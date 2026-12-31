// Command server is a headless HTTP server that converts PDF to DOCX.
//
// Build (Docker, with OCR):
//
//	./build_server.sh
//
// The server exposes four endpoints:
//
//	POST /convert/image  → screenshot DOCX (always works)
//	POST /convert/image/legacy → screenshot DOCX with pageBreakBefore page
//	                             breaks (compatible with old WPS builds)
//	POST /convert/text   → text-layer DOCX (extract text for native PDFs, OCR for scans)
//	POST /convert/doc    → .doc to .docx conversion (via LibreOffice)
//	POST /convert/pdf    → .docx / .doc to PDF conversion (via LibreOffice)
//	POST /extract/txt    → plain text string (PDF or DOCX input; OCR for image-only content)
//	DELETE /cache/clear  → clear the persistent result cache
package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"

	"docutil/internal/cache"
	"docutil/internal/doc"
	"docutil/internal/ocr"
	"docutil/internal/pdf"
	"docutil/internal/slogutil"
	"docutil/internal/taskid"
)

// resultCache is the process-wide result cache. It is initialised in main and
// remains nil only if initialisation failed (which is a fatal startup error).
var resultCache *cache.Cache

func main() {
	// Default handler writes to stderr so docker logs works.
	logWriters := []io.Writer{os.Stderr}

	// If LOG_DIR is set, also write to a daily rotating log file. The previous
	// day's log is gzip-compressed as server.log.<date>.gz on rotation.
	if logDir := os.Getenv("LOG_DIR"); logDir != "" {
		if err := os.MkdirAll(logDir, 0755); err != nil {
			fmt.Fprintf(os.Stderr, "WARN: cannot create LOG_DIR %s: %v\n", logDir, err)
		} else {
			logFile, err := slogutil.NewDailyWriter(logDir, "server.log")
			if err != nil {
				fmt.Fprintf(os.Stderr, "WARN: cannot open log file in %s: %v\n", logDir, err)
			} else {
				defer logFile.Close()
				logWriters = append(logWriters, logFile)
				fmt.Fprintf(os.Stderr, "Logging to %s (daily rotation, gzip-compressed)\n",
					filepath.Join(logDir, "server.log"))
			}
		}
	}

	slogger := slog.New(slogutil.NewHandler(io.MultiWriter(logWriters...), &slog.HandlerOptions{
		Level: slogLevel(),
	}))
	slog.SetDefault(slogger)

	// ── Result cache ────────────────────────────────────────────────────
	cacheDB := os.Getenv("CACHE_DB")
	if cacheDB == "" {
		cacheDB = "cache.db"
	}
	if !filepath.IsAbs(cacheDB) {
		if exe, err := os.Executable(); err == nil {
			cacheDB = filepath.Join(filepath.Dir(exe), cacheDB)
		}
	}

	cacheMaxMB, _ := strconv.Atoi(os.Getenv("CACHE_MAX_MB"))
	if cacheMaxMB <= 0 {
		cacheMaxMB = 2048 // 2 GiB
	}

	cacheTTLHours, _ := strconv.Atoi(os.Getenv("CACHE_TTL_HOURS"))
	if cacheTTLHours <= 0 {
		cacheTTLHours = 168 // 7 days
	}

	var err error
	resultCache, err = cache.Open(cacheDB, cache.Options{
		MaxBytes: int64(cacheMaxMB) << 20,
		TTL:      time.Duration(cacheTTLHours) * time.Hour,
	})
	if err != nil {
		slog.Error("open cache db failed", "path", cacheDB, "error", err)
		os.Exit(1)
	}
	defer resultCache.Close()
	slog.Info("cache opened",
		"path", cacheDB,
		"max_mb", cacheMaxMB,
		"ttl_hours", cacheTTLHours,
	)

	// Verify all required OCR models are present before serving. The server
	// always integrates OCR (text conversion, extraction, seal detection), so
	// a missing model is a fatal startup error. Models are still lazily
	// loaded at runtime.
	baseDir, _ := os.Getwd()
	if exe, err := os.Executable(); err == nil {
		baseDir = filepath.Dir(exe)
	}
	if err := ocr.CheckAllModels(baseDir); err != nil {
		slog.Error("required OCR models not found", "error", err)
		os.Exit(1)
	}

	port := os.Getenv("PORT")
	if port == "" {
		port = "20002"
	}

	// Enforce a cap on concurrent OCR-bound conversions (default 4).
	maxConcurrent := maxConcurrentConversions()

	mux := http.NewServeMux()
	mux.HandleFunc("POST /convert/image", limit(maxConcurrent, handleConvertImage))
	mux.HandleFunc("POST /convert/image/legacy", limit(maxConcurrent, handleConvertImageLegacy))
	mux.HandleFunc("POST /convert/text", limit(maxConcurrent, handleConvertText))
	mux.HandleFunc("POST /convert/doc", limit(maxConcurrent, handleConvertDoc))
	mux.HandleFunc("POST /convert/pdf", limit(maxConcurrent, handleConvertPdf))
	mux.HandleFunc("POST /extract/txt", limit(maxConcurrent, handleExtractTxt))
	mux.HandleFunc("GET /health", handleHealth)
	mux.HandleFunc("DELETE /cache/clear", handleCacheClear)

	srv := &http.Server{
		Addr:         ":" + port,
		Handler:      withLogging(mux),
		ReadTimeout:  60 * time.Second,
		WriteTimeout: 300 * time.Second,
		IdleTimeout:  120 * time.Second,
	}

	// Graceful shutdown on SIGTERM / SIGINT.
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	errCh := make(chan error, 1)
	go func() {
		certFile := os.Getenv("TLS_CERT_FILE")
		keyFile := os.Getenv("TLS_KEY_FILE")
		tlsEnabled := false
		if certFile != "" && keyFile != "" {
			if _, err := os.Stat(certFile); err != nil {
				slog.Warn("TLS_CERT_FILE set but not found, falling back to HTTP", "file", certFile, "error", err)
			} else if _, err := os.Stat(keyFile); err != nil {
				slog.Warn("TLS_KEY_FILE set but not found, falling back to HTTP", "file", keyFile, "error", err)
			} else {
				slog.Info("TLS enabled", "cert", certFile, "key", keyFile)
				tlsEnabled = true
				errCh <- srv.ListenAndServeTLS(certFile, keyFile)
			}
		}
		if !tlsEnabled {
			errCh <- srv.ListenAndServe()
		}
	}()

	slog.Info("server starting", "port", port, "max_concurrent", maxConcurrent)

	select {
	case err := <-errCh:
		if err != http.ErrServerClosed {
			slog.Error("server fatal", "error", err)
			os.Exit(1)
		}
	case <-ctx.Done():
		slog.Info("shutting down gracefully")
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		if err := srv.Shutdown(shutdownCtx); err != nil {
			slog.Warn("graceful shutdown timed out, forcing close", "error", err)
			srv.Close()
		}
	}
}

func slogLevel() slog.Level {
	switch os.Getenv("LOG_LEVEL") {
	case "debug":
		return slog.LevelDebug
	case "warn":
		return slog.LevelWarn
	case "error":
		return slog.LevelError
	default:
		return slog.LevelInfo
	}
}

func maxConcurrentConversions() int {
	s := os.Getenv("MAX_CONCURRENT_CONVERSIONS")
	if s == "" {
		return 4
	}
	n, err := strconv.Atoi(s)
	if err != nil || n <= 0 {
		return 4
	}
	return n
}

// ── Middleware ────────────────────────────────────────────────────────────────

func withLogging(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		id := taskid.New()
		ctx := taskid.WithValue(r.Context(), id)
		r = r.WithContext(ctx)

		// Expose the task id to the client so it can correlate its request
		// with the server logs and the response body.
		w.Header().Set("X-Task-Id", id)

		next.ServeHTTP(w, r)
		slog.InfoContext(ctx, "request",
			"method", r.Method,
			"path", r.URL.Path,
			"remote", r.RemoteAddr,
			"duration_ms", time.Since(start).Milliseconds(),
		)
	})
}

// limit returns a handler that rejects requests with 429 Too Many Requests when
// concurrency exceeds capacity.
func limit(n int, next http.HandlerFunc) http.HandlerFunc {
	if n <= 0 {
		// Unbounded (should not happen with current defaults).
		return next
	}
	sema := make(chan struct{}, n)
	return func(w http.ResponseWriter, r *http.Request) {
		select {
		case sema <- struct{}{}:
			defer func() { <-sema }()
			next(w, r)
		default:
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusTooManyRequests)
			json.NewEncoder(w).Encode(map[string]string{"error": "too many concurrent requests"})
		}
	}
}

// ── Handlers ─────────────────────────────────────────────────────────────────

func handleHealth(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	if _, err := w.Write([]byte(`{"status":"ok"}`)); err != nil {
		slog.WarnContext(r.Context(), "health response write failed", "error", err)
	}
}

func handleCacheClear(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	before := resultCache.TotalBytes()
	if err := resultCache.Clear(); err != nil {
		slog.ErrorContext(ctx, "cache clear failed", "size_before_bytes", before, "error", err)
		http.Error(w, "cache clear failed", http.StatusInternalServerError)
		return
	}
	slog.InfoContext(ctx, "cache cleared",
		"size_before_bytes", before,
		"size_after_bytes", resultCache.TotalBytes(),
	)
	w.Header().Set("Content-Type", "application/json")
	if _, err := w.Write([]byte(`{"status":"cleared"}`)); err != nil {
		slog.WarnContext(ctx, "cache clear response write failed", "error", err)
	}
}

func handleConvertImage(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	hotwords := doc.ParseHotwords(r.FormValue("hotwords"))
	slog.InfoContext(ctx, "conversion started with hotwords", "hotwords_count", len(hotwords), "hotwords", hotwords)
	convertAndServe(w, r, doc.ModeImage, hotwords, false)
}

func handleConvertImageLegacy(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	hotwords := doc.ParseHotwords(r.FormValue("hotwords"))
	slog.InfoContext(ctx, "legacy conversion started with hotwords", "hotwords_count", len(hotwords), "hotwords", hotwords)
	convertAndServe(w, r, doc.ModeImage, hotwords, true)
}

func handleConvertText(w http.ResponseWriter, r *http.Request) {
	slog.InfoContext(r.Context(), "text conversion started")
	convertAndServe(w, r, doc.ModeText, nil, false)
}

func handleConvertDoc(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	docTmp, headerFilename, fileHash, err := saveUpload(w, r)
	if err != nil {
		return
	}
	defer os.Remove(docTmp)

	// Validate file type: only OLE2 (.doc) files accepted.
	if !doc.IsOLE2File(docTmp) {
		slog.WarnContext(ctx, "unsupported file type for /convert/doc", "filename", headerFilename)
		http.Error(w, "unsupported file type: only .doc (OLE2) files are accepted for /convert/doc", http.StatusBadRequest)
		return
	}

	// Cache hit: return the previously generated .docx without re-running
	// LibreOffice.
	if data, ok := resultCache.Get(cache.BucketDoc, fileHash); ok {
		slog.InfoContext(ctx, "doc conversion cache hit", "filename", headerFilename, "cache_key", shortKey(fileHash))
		serveDocxBytes(ctx, w, data, docxFilename(headerFilename, doc.ModeImage))
		return
	}

	slog.InfoContext(ctx, "doc conversion started", "filename", headerFilename)

	start := time.Now()
	docxPath, cleanup, err := doc.ConvertOLE2ToDocx(ctx, docTmp)
	if err != nil {
		slog.ErrorContext(ctx, "doc conversion failed",
			"filename", headerFilename,
			"error", err,
			"duration_ms", time.Since(start).Milliseconds(),
		)
		http.Error(w, fmt.Sprintf("conversion failed: %v", err), http.StatusInternalServerError)
		return
	}
	defer cleanup()
	defer os.Remove(docxPath)

	slog.InfoContext(ctx, "doc conversion done",
		"filename", headerFilename,
		"output", filepath.Base(docxPath),
		"output_size_bytes", outputFileSize(docxPath),
		"duration_ms", time.Since(start).Milliseconds(),
	)

	docxData, err := os.ReadFile(docxPath)
	if err != nil {
		slog.ErrorContext(ctx, "read result failed", "error", err)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	if err := resultCache.Put(cache.BucketDoc, fileHash, docxData); err != nil {
		slog.WarnContext(ctx, "cache put failed", "bucket", cache.BucketDoc, "error", err)
	}

	serveDocxBytes(ctx, w, docxData, docxFilename(headerFilename, doc.ModeImage))
}

func handleConvertPdf(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	pdfTmp, headerFilename, fileHash, err := saveUpload(w, r)
	if err != nil {
		return
	}
	defer os.Remove(pdfTmp)

	// Accept both .docx (ZIP with word/document.xml) and .doc (OLE2).
	isDocx := doc.IsDocx(pdfTmp)
	isDoc := doc.IsOLE2File(pdfTmp)
	if !isDocx && !isDoc {
		slog.WarnContext(ctx, "unsupported file type for /convert/pdf", "filename", headerFilename)
		http.Error(w, "unsupported file type: only .docx (OOXML) and .doc (OLE2) files are accepted for /convert/pdf", http.StatusBadRequest)
		return
	}

	// Cache hit: return the previously generated PDF without re-running
	// LibreOffice.
	if data, ok := resultCache.Get(cache.BucketPDF, fileHash); ok {
		slog.InfoContext(ctx, "pdf conversion cache hit", "filename", headerFilename, "cache_key", shortKey(fileHash))
		w.Header().Set("Content-Type", "application/pdf")
		w.Header().Set("Content-Disposition", fmt.Sprintf(`inline; filename="%s"`, pdfFilename(headerFilename)))
		if _, err := w.Write(data); err != nil {
			slog.WarnContext(ctx, "pdf conversion write failed", "error", err)
		}
		return
	}

	slog.InfoContext(ctx, "pdf conversion started", "filename", headerFilename)

	start := time.Now()
	pdfPath, cleanup, err := doc.ConvertToPdf(ctx, pdfTmp)
	if err != nil {
		slog.ErrorContext(ctx, "pdf conversion failed",
			"filename", headerFilename,
			"error", err,
			"duration_ms", time.Since(start).Milliseconds(),
		)
		http.Error(w, fmt.Sprintf("pdf conversion failed: %v", err), http.StatusInternalServerError)
		return
	}
	defer cleanup()
	defer os.Remove(pdfPath)

	slog.InfoContext(ctx, "pdf conversion done",
		"filename", headerFilename,
		"output", filepath.Base(pdfPath),
		"output_size_bytes", outputFileSize(pdfPath),
		"pages", pdf.PageCount(pdfPath),
		"duration_ms", time.Since(start).Milliseconds(),
	)

	pdfData, err := os.ReadFile(pdfPath)
	if err != nil {
		slog.ErrorContext(ctx, "read result failed", "error", err)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	if err := resultCache.Put(cache.BucketPDF, fileHash, pdfData); err != nil {
		slog.WarnContext(ctx, "cache put failed", "bucket", cache.BucketPDF, "error", err)
	}

	w.Header().Set("Content-Type", "application/pdf")
	w.Header().Set("Content-Disposition", fmt.Sprintf(`inline; filename="%s"`, pdfFilename(headerFilename)))
	if _, err := w.Write(pdfData); err != nil {
		slog.WarnContext(ctx, "pdf conversion write failed", "error", err)
	}
}

func handleExtractTxt(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	pdfTmp, filename, fileHash, err := saveUpload(w, r)
	if err != nil {
		return
	}
	defer os.Remove(pdfTmp)

	// Cache hit: return the stored JSON without re-extracting.
	if data, ok := resultCache.Get(cache.BucketExtract, fileHash); ok {
		textChars, ocrConf := extractStatsFromCache(data)
		slog.InfoContext(ctx, "extract text cache hit",
			"filename", filename,
			"cache_key", shortKey(fileHash),
			"text_chars", textChars,
			"ocr_confidence", ocrConf,
		)

		// Inject this request's task_id into the response without mutating the
		// cached payload.
		data, err = injectTaskID(data, taskid.FromContext(ctx))
		if err != nil {
			slog.WarnContext(ctx, "inject task_id into cached extract result failed", "error", err)
		}

		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		if _, err := w.Write(data); err != nil {
			slog.WarnContext(ctx, "extract text cache write failed", "error", err)
		}
		return
	}

	slog.InfoContext(ctx, "extract text started", "filename", filename)

	start := time.Now()
	result, err := pdf.ExtractText(ctx, pdfTmp)
	if err != nil {
		slog.ErrorContext(ctx, "extract text failed",
			"filename", filename,
			"error", err,
			"duration_ms", time.Since(start).Milliseconds(),
		)
		http.Error(w, fmt.Sprintf("extract text failed: %v", err), http.StatusInternalServerError)
		return
	}

	slog.InfoContext(ctx, "extract text done",
		"filename", filename,
		"text_chars", len([]rune(result.Text)),
		"ocr_confidence", result.OCRConfidence,
		"duration_ms", time.Since(start).Milliseconds(),
	)

	// Extraction allocates significant Go heap (DB postprocess, segmentation
	// maps).  Trigger a GC cycle now so the heap shrinks before long idle
	// gaps, rather than holding onto the peak until the next automatic GC.
	runtime.GC()

	data, err := json.Marshal(result)
	if err != nil {
		slog.ErrorContext(ctx, "marshal extract result failed", "error", err)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	if err := resultCache.Put(cache.BucketExtract, fileHash, data); err != nil {
		slog.WarnContext(ctx, "cache put failed", "bucket", cache.BucketExtract, "error", err)
	}

	// Inject task_id into the JSON response without mutating the cached payload.
	data, err = injectTaskID(data, taskid.FromContext(ctx))
	if err != nil {
		slog.WarnContext(ctx, "inject task_id into extract result failed", "error", err)
	}

	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	if _, err := w.Write(data); err != nil {
		slog.WarnContext(ctx, "extract text write failed", "error", err)
	}
}

func convertAndServe(w http.ResponseWriter, r *http.Request, mode doc.ConvertMode, hotwords []string, legacy bool) {
	ctx := r.Context()
	pdfTmp, headerFilename, fileHash, err := saveUpload(w, r)
	if err != nil {
		return
	}
	defer os.Remove(pdfTmp)

	// Validate file type: /convert/image and /convert/text require PDF.
	if !isPDFFile(pdfTmp) {
		slog.WarnContext(ctx, "unsupported file type for conversion", "filename", headerFilename)
		http.Error(w, "unsupported file type: only PDF files are accepted for /convert/image and /convert/text", http.StatusBadRequest)
		return
	}

	bucket, key := convertCacheKey(mode, fileHash, hotwords, legacy)

	// Cache hit: return the previously generated .docx without re-converting.
	if data, ok := resultCache.Get(bucket, key); ok {
		slog.InfoContext(ctx, "conversion cache hit",
			"filename", headerFilename,
			"mode", mode,
			"legacy", legacy,
			"cache_key", shortKey(key),
		)
		serveDocxBytes(ctx, w, data, docxFilename(headerFilename, mode))
		return
	}

	slog.InfoContext(ctx, "conversion started",
		"filename", headerFilename,
		"mode", mode,
		"legacy", legacy,
	)

	// Convert.
	convStart := time.Now()
	var docxPath string
	if mode == doc.ModeImage && legacy {
		docxPath, err = pdf.ConvertImageLegacyContext(ctx, pdfTmp, hotwords, func(pct float64) {})
	} else if len(hotwords) > 0 && mode == doc.ModeImage {
		docxPath, err = pdf.ConvertContext(ctx, pdfTmp, mode, hotwords, func(pct float64) {})
	} else {
		docxPath, err = pdf.ConvertContext(ctx, pdfTmp, mode, nil, func(pct float64) {})
	}
	convDuration := time.Since(convStart)

	if err != nil {
		slog.ErrorContext(ctx, "conversion failed",
			"filename", headerFilename,
			"error", err,
			"duration_ms", convDuration.Milliseconds(),
			"mode", mode,
			"legacy", legacy,
		)
		http.Error(w, fmt.Sprintf("conversion failed: %v", err), http.StatusInternalServerError)
		return
	}
	defer os.Remove(docxPath)

	slog.InfoContext(ctx, "conversion done",
		"filename", headerFilename,
		"output", filepath.Base(docxPath),
		"duration_ms", convDuration.Milliseconds(),
		"mode", mode,
		"legacy", legacy,
	)

	docxData, err := os.ReadFile(docxPath)
	if err != nil {
		slog.ErrorContext(ctx, "read result failed", "error", err)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	if err := resultCache.Put(bucket, key, docxData); err != nil {
		slog.WarnContext(ctx, "cache put failed", "bucket", bucket, "error", err)
	}

	serveDocxBytes(ctx, w, docxData, docxFilename(headerFilename, mode))
}

// convertCacheKey returns the (bucket, key) pair for a PDF conversion. Image
// mode includes a canonicalised hotword hash so that different hotword sets
// cache independently; text mode has no hotwords so it keys on the file alone.
// The legacy image mode uses a separate bucket because its page-break strategy
// produces different bytes from the standard image mode.
func convertCacheKey(mode doc.ConvertMode, fileHash []byte, hotwords []string, legacy bool) (string, []byte) {
	if mode == doc.ModeText {
		return cache.BucketText, fileHash
	}
	if legacy {
		return cache.BucketImageLegacy, imageCacheKey(fileHash, hotwords)
	}

	return cache.BucketImage, imageCacheKey(fileHash, hotwords)
}

// imageCacheKey builds the cache key for an image-mode conversion, including a
// canonicalised hotword hash so different hotword sets cache independently.
func imageCacheKey(fileHash []byte, hotwords []string) []byte {
	key := make([]byte, len(fileHash)+sha256.Size)
	copy(key, fileHash)
	h := sha256.New()
	if len(hotwords) > 0 {
		canon := make([]string, len(hotwords))
		for i, hw := range hotwords {
			canon[i] = strings.ToLower(hw)
		}
		sort.Strings(canon)
		// De-duplicate adjacent equal entries.
		uniq := canon[:0]
		for i, s := range canon {
			if i == 0 || s != canon[i-1] {
				uniq = append(uniq, s)
			}
		}
		for _, s := range uniq {
			h.Write([]byte(s))
			h.Write([]byte{0})
		}
	}
	sum := h.Sum(nil)
	copy(key[len(fileHash):], sum)
	return key
}

// shortKey returns a short hex identifier for a cache key (first 8 bytes of
// its SHA-256), for human-readable log correlation.
func shortKey(key []byte) string {
	sum := sha256.Sum256(key)
	return hex.EncodeToString(sum[:4])
}

// injectTaskID adds a top-level "task_id" field to a JSON object byte slice
// without mutating the original (which may be cached).  It returns the input
// unchanged on a non-nil error.
func injectTaskID(data []byte, id string) ([]byte, error) {
	if id == "" {
		return data, nil
	}

	var obj map[string]json.RawMessage
	if err := json.Unmarshal(data, &obj); err != nil {
		return data, err
	}
	if obj == nil {
		obj = make(map[string]json.RawMessage)
	}
	obj["task_id"] = json.RawMessage(strconv.Quote(id))

	out, err := json.Marshal(obj)
	if err != nil {
		return data, err
	}
	return out, nil
}

// extractStatsFromCache parses a cached /extract/txt JSON payload and returns
// its text length (in runes) and OCR confidence for logging.  On parse failure
// it returns -1, -1 so the cache-hit log line is still emitted.
func extractStatsFromCache(data []byte) (textChars int, ocrConf float64) {
	var result struct {
		Text          string  `json:"text"`
		OCRConfidence float64 `json:"ocr_confidence"`
	}
	if err := json.Unmarshal(data, &result); err != nil {
		return -1, -1
	}
	return len([]rune(result.Text)), result.OCRConfidence
}

// serveDocxBytes writes a DOCX payload with the appropriate headers.
func serveDocxBytes(ctx context.Context, w http.ResponseWriter, data []byte, filename string) {
	w.Header().Set("Content-Type", "application/vnd.openxmlformats-officedocument.wordprocessingml.document")
	w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="%s"`, filename))
	if _, err := w.Write(data); err != nil {
		slog.WarnContext(ctx, "stream response interrupted", "error", err)
	}
}

// saveUpload reads a multipart file upload, writes it to a temp file, and
// computes the file's SHA-256 content hash for cache keying.
// On success it returns the temp file path, original filename, and hash.
// On error it writes the HTTP error and returns a non-nil err.
func saveUpload(w http.ResponseWriter, r *http.Request) (tmpPath, filename string, fileHash []byte, err error) {
	ctx := r.Context()
	r.Body = http.MaxBytesReader(w, r.Body, 64<<20)
	if err := r.ParseMultipartForm(32 << 20); err != nil {
		slog.WarnContext(ctx, "parse multipart failed", "error", err)
		http.Error(w, fmt.Sprintf("failed to parse form: %v", err), http.StatusBadRequest)
		return "", "", nil, err
	}
	defer r.MultipartForm.RemoveAll()

	file, header, err := r.FormFile("file")
	if err != nil {
		slog.WarnContext(ctx, "missing file field", "error", err)
		http.Error(w, "missing file field", http.StatusBadRequest)
		return "", "", nil, err
	}
	defer file.Close()

	// Preserve the original extension for correct MIME/magic detection.
	ext := filepath.Ext(header.Filename)
	if ext == "" {
		ext = ".tmp"
	}
	tmp, err := os.CreateTemp("", "docutil-*"+ext)
	if err != nil {
		slog.ErrorContext(ctx, "create temp file failed", "error", err)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return "", "", nil, err
	}

	hasher := sha256.New()
	if _, err := io.Copy(io.MultiWriter(tmp, hasher), file); err != nil {
		tmp.Close()
		os.Remove(tmp.Name())
		slog.ErrorContext(ctx, "write temp file failed", "error", err)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return "", "", nil, err
	}
	tmp.Close()

	slog.InfoContext(ctx, "upload saved",
		"filename", header.Filename,
		"size_bytes", header.Size,
		"sha256", hex.EncodeToString(hasher.Sum(nil)),
	)

	// Warn when the actual content type disagrees with the filename
	// extension.  Dispatch is done by magic bytes (not the extension), so this
	// is informational — it surfaces files that were saved with the wrong
	// extension, which is a common source of confusing downstream failures.
	if implied := extensionImpliesKind(header.Filename); implied != "" {
		if kind := detectContentKind(tmp.Name()); kind != implied {
			slog.WarnContext(ctx, "upload content type does not match filename extension",
				"filename", header.Filename,
				"extension_says", implied,
				"content_is", kind,
			)
		}
	}

	return tmp.Name(), header.Filename, hasher.Sum(nil), nil
}

// detectContentKind returns a short content-type label based on the file's
// magic bytes, independent of the filename extension.
func detectContentKind(path string) string {
	switch {
	case isPDFFile(path):
		return "pdf"
	case doc.IsDocx(path):
		return "docx"
	case doc.IsOLE2File(path):
		return "ole2-doc"
	default:
		return "unknown"
	}
}

// extensionImpliesKind maps a filename extension to the content kind it
// implies, or "" for extensions we don't type-check against.
func extensionImpliesKind(filename string) string {
	switch strings.ToLower(filepath.Ext(filename)) {
	case ".pdf":
		return "pdf"
	case ".docx":
		return "docx"
	case ".doc":
		return "ole2-doc"
	default:
		return ""
	}
}

// isPDFFile checks whether the file at path is a PDF by magic bytes.
func isPDFFile(path string) bool {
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
	// "%PDF"
	return magic[0] == '%' && magic[1] == 'P' && magic[2] == 'D' && magic[3] == 'F'
}

func docxFilename(pdfName string, mode doc.ConvertMode) string {
	ext := filepath.Ext(pdfName)
	base := pdfName[:len(pdfName)-len(ext)]
	if mode == doc.ModeText {
		return base + ".text.docx"
	}
	return base + ".docx"
}

func pdfFilename(name string) string {
	ext := filepath.Ext(name)
	base := name[:len(name)-len(ext)]
	return base + ".pdf"
}

// outputFileSize returns the size of the file at path in bytes, or -1 on error,
// so the log line can still be emitted even if the stat fails.
func outputFileSize(path string) int64 {
	info, err := os.Stat(path)
	if err != nil {
		return -1
	}
	return info.Size()
}
