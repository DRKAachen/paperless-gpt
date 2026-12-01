package ocr

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/gardar/ocrchestra/pkg/hocr"
	"github.com/gardar/ocrchestra/pkg/pdfocr"
	"github.com/stretchr/testify/require"
)

// TestDoclingLiveTextLayer runs PDF -> docling -> hOCR -> searchable PDF
// against a running docling-serve. Skipped unless DOCLING_LIVE_PDF is set;
// artifacts go to DOCLING_LIVE_OUT. The raw response is cached as
// docling-response.json and reused; delete it to force a fresh conversion.
func TestDoclingLiveTextLayer(t *testing.T) {
	pdfPath := os.Getenv("DOCLING_LIVE_PDF")
	if pdfPath == "" {
		t.Skip("set DOCLING_LIVE_PDF (and DOCLING_LIVE_URL for a fresh conversion) to run the live docling test")
	}

	outDir := os.Getenv("DOCLING_LIVE_OUT")
	if outDir == "" {
		outDir = "."
	}

	pdfData, err := os.ReadFile(pdfPath)
	require.NoError(t, err)

	cachePath := filepath.Join(outDir, "docling-response.json")
	raw, err := os.ReadFile(cachePath)
	if err != nil {
		serverURL := os.Getenv("DOCLING_LIVE_URL")
		require.NotEmpty(t, serverURL, "no cached response at %s, set DOCLING_LIVE_URL to convert", cachePath)

		start := time.Now()
		raw, err = convertWithDocling(t, serverURL, pdfData)
		require.NoError(t, err)
		t.Logf("docling took %s", time.Since(start).Round(time.Second))

		// Caching a failure would make every later run fail on stale data.
		var probe DoclingConvertResponse
		if json.Unmarshal(raw, &probe) == nil && probe.Status == "success" {
			require.NoError(t, os.WriteFile(cachePath, raw, 0o644))
		} else {
			t.Logf("not caching unsuccessful response: %s", firstBytes(raw, 400))
		}
	} else {
		t.Logf("using cached docling response (%d bytes)", len(raw))
	}

	var response DoclingConvertResponse
	require.NoError(t, json.Unmarshal(raw, &response))
	require.Equal(t, "success", response.Status)
	require.NotNil(t, response.Document.JSONContent, "docling returned no json_content")

	text := response.Document.TextContent
	if text == "" {
		text = response.Document.MdContent
	}
	require.NoError(t, os.WriteFile(filepath.Join(outDir, "docling-text.md"), []byte(text), 0o644))

	pages, err := hocrPagesFromDoclingDocument(response.Document.JSONContent, 0)
	require.NoError(t, err)

	// Build the document exactly as the provider does.
	provider := &DoclingProvider{enableHOCR: true, hocrPages: pages}
	hocrDoc, err := provider.GetHOCRDocument()
	require.NoError(t, err)
	t.Logf("hOCR pages: %d", len(hocrDoc.Pages))

	// The renderer scales each word to fill its box, so an over-wide box
	// means letters several times too large.
	oversized := 0
	totalWords := 0
	for _, page := range hocrDoc.Pages {
		words := 0
		for _, paragraph := range page.Paragraphs {
			for _, line := range paragraph.Lines {
				lineHeight := line.BBox.Y2 - line.BBox.Y1
				for _, word := range line.Words {
					words++
					runes := len([]rune(word.Text))
					if runes == 0 {
						continue
					}
					if (word.BBox.X2-word.BBox.X1)/float64(runes) > lineHeight*maxCharWidthRatio+0.001 {
						oversized++
						t.Logf("oversized word on page %d: %q", page.PageNumber, word.Text)
					}
				}
			}
		}
		totalWords += words
		t.Logf("page %d: %.0fx%.0f pt, %d paragraphs, %d words",
			page.PageNumber, page.BBox.X2, page.BBox.Y2, len(page.Paragraphs), words)
	}
	t.Logf("total words: %d", totalWords)
	require.Zero(t, oversized, "words wider than their line height render far too large")

	html, err := hocr.GenerateHOCRDocument(hocrDoc)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(filepath.Join(outDir, "docling.hocr.html"), []byte(html), 0o644))

	config := pdfocr.DefaultConfig()
	config.LogWarnings = false

	searchable, err := pdfocr.ApplyOCR(pdfData, hocrDoc, config)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(filepath.Join(outDir, "searchable.pdf"), searchable, 0o644))

	detection, err := pdfocr.DetectOCR(searchable, config)
	require.NoError(t, err)
	require.True(t, detection.HasLayerOCR, "output PDF must carry an OCR layer")

	// A second copy with visible text, to check placement by eye.
	debugConfig := config
	debugConfig.Debug = true
	debugPDF, err := pdfocr.ApplyOCR(pdfData, hocrDoc, debugConfig)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(filepath.Join(outDir, "searchable-debug.pdf"), debugPDF, 0o644))
}

// convertWithDocling posts the PDF with the fields the provider sends.
func convertWithDocling(t *testing.T, serverURL string, pdfData []byte) ([]byte, error) {
	t.Helper()

	var body bytes.Buffer
	writer := multipart.NewWriter(&body)

	part, err := writer.CreateFormFile("files", "document.pdf")
	require.NoError(t, err)
	_, err = part.Write(pdfData)
	require.NoError(t, err)

	engine := os.Getenv("DOCLING_LIVE_ENGINE")
	if engine == "" {
		engine = "easyocr"
	}
	for field, value := range map[string]string{
		"do_ocr":            "true",
		"pipeline":          "standard",
		"ocr_engine":        engine,
		"image_export_mode": "placeholder",
	} {
		require.NoError(t, writer.WriteField(field, value))
	}
	// One ocr_lang field per language, in order of preference.
	for _, lang := range strings.Split(os.Getenv("DOCLING_LIVE_LANG"), ",") {
		if lang = strings.TrimSpace(lang); lang != "" {
			require.NoError(t, writer.WriteField("ocr_lang", lang))
		}
	}
	// ocr_preset is the current selector; ocr_engine is deprecated upstream.
	if preset := os.Getenv("DOCLING_LIVE_PRESET"); preset != "" {
		require.NoError(t, writer.WriteField("ocr_preset", preset))
	}
	t.Logf("docling request: engine=%s preset=%s lang=%q",
		engine, os.Getenv("DOCLING_LIVE_PRESET"), os.Getenv("DOCLING_LIVE_LANG"))
	require.NoError(t, writer.WriteField("to_formats", "md"))
	require.NoError(t, writer.WriteField("to_formats", "json"))
	require.NoError(t, writer.Close())

	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Minute)
	defer cancel()

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, serverURL+"/v1/convert/file", &body)
	require.NoError(t, err)
	req.Header.Set("Content-Type", writer.FormDataContentType())
	req.Header.Set("Accept", "application/json")

	client := &http.Client{Timeout: 90 * time.Minute}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("docling returned %d: %s", resp.StatusCode, raw)
	}
	return raw, nil
}

// firstBytes trims a response body for log output.
func firstBytes(b []byte, n int) string {
	if len(b) <= n {
		return string(b)
	}
	return string(b[:n]) + "..."
}
