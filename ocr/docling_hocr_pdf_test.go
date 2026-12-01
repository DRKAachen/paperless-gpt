package ocr

import (
	"bytes"
	"testing"

	"codeberg.org/go-pdf/fpdf"
	"github.com/gardar/ocrchestra/pkg/pdfocr"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// blankA4PDF builds a one-page A4 document to stand in for a scan.
func blankA4PDF(t *testing.T) []byte {
	t.Helper()

	pdf := fpdf.New("P", "pt", "A4", "")
	pdf.AddPage()
	pdf.SetFont("Helvetica", "", 12)
	pdf.Text(70, 60, "scanned page image")

	var buf bytes.Buffer
	require.NoError(t, pdf.Output(&buf))
	return buf.Bytes()
}

// TestDoclingHOCRProducesPDFTextLayer walks docling geometry -> hOCR -> PDF.
func TestDoclingHOCRProducesPDFTextLayer(t *testing.T) {
	doc := parseDoclingJSON(t, doclingJSONTwoPages)

	pages, err := hocrPagesFromDoclingDocument(doc, 0)
	require.NoError(t, err)

	// The stand-in PDF has one page.
	provider := &DoclingProvider{enableHOCR: true, hocrPages: pages[:1]}
	hocrDoc, err := provider.GetHOCRDocument()
	require.NoError(t, err)

	config := pdfocr.DefaultConfig()
	config.LogWarnings = false

	out, err := pdfocr.ApplyOCR(blankA4PDF(t), hocrDoc, config)
	require.NoError(t, err)
	require.NotEmpty(t, out)

	detection, err := pdfocr.DetectOCR(out, config)
	require.NoError(t, err)
	assert.True(t, detection.HasLayerOCR, "the generated PDF must carry an OCR text layer")
}

// TestDoclingHOCRPageSizeMatchesPDF guards what ApplyOCR rests on: the hOCR
// page box must be the page size in points, not pixels at some DPI.
func TestDoclingHOCRPageSizeMatchesPDF(t *testing.T) {
	doc := parseDoclingJSON(t, doclingJSONTwoPages)

	pages, err := hocrPagesFromDoclingDocument(doc, 0)
	require.NoError(t, err)

	// A4 in points, as docling reports it.
	assert.InDelta(t, 595.0, pages[0].BBox.X2, 0.5)
	assert.InDelta(t, 842.0, pages[0].BBox.Y2, 0.5)
	assert.Equal(t, 0.0, pages[0].BBox.X1)
	assert.Equal(t, 0.0, pages[0].BBox.Y1)
}
