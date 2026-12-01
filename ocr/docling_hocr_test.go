package ocr

import (
	"encoding/json"
	"math"
	"strings"
	"testing"

	"github.com/gardar/ocrchestra/pkg/hocr"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const doclingJSONTwoPages = `{
  "schema_name": "DoclingDocument",
  "name": "scan",
  "pages": {
    "1": {"page_no": 1, "size": {"width": 595.0, "height": 842.0}},
    "2": {"page_no": 2, "size": {"width": 595.0, "height": 842.0}}
  },
  "texts": [
    {
      "label": "section_header",
      "text": "Invoice",
      "prov": [{"page_no": 1, "bbox": {"l": 70.0, "t": 800.0, "r": 200.0, "b": 780.0, "coord_origin": "BOTTOMLEFT"}}]
    },
    {
      "label": "text",
      "text": "Dear Sir or Madam, please find enclosed the invoice for the month of November.",
      "prov": [{"page_no": 1, "bbox": {"l": 70.0, "t": 760.0, "r": 520.0, "b": 700.0, "coord_origin": "BOTTOMLEFT"}}]
    },
    {
      "label": "text",
      "text": "Page two",
      "prov": [{"page_no": 2, "bbox": {"l": 70.0, "t": 800.0, "r": 300.0, "b": 788.0, "coord_origin": "BOTTOMLEFT"}}]
    }
  ],
  "tables": [
    {
      "prov": [{"page_no": 1, "bbox": {"l": 70.0, "t": 650.0, "r": 520.0, "b": 600.0, "coord_origin": "BOTTOMLEFT"}}],
      "data": {
        "table_cells": [
          {"text": "Item", "bbox": {"l": 70.0, "t": 650.0, "r": 200.0, "b": 638.0, "coord_origin": "BOTTOMLEFT"}},
          {"text": "no box"}
        ]
      }
    }
  ]
}`

func parseDoclingJSON(t *testing.T, raw string) *doclingDocument {
	t.Helper()
	var doc doclingDocument
	require.NoError(t, json.Unmarshal([]byte(raw), &doc))
	return &doc
}

func collectWords(page hocr.Page) []hocr.Word {
	var words []hocr.Word
	for _, paragraph := range page.Paragraphs {
		for _, line := range paragraph.Lines {
			words = append(words, line.Words...)
		}
	}
	return words
}

func TestHOCRPagesFromDoclingDocument(t *testing.T) {
	doc := parseDoclingJSON(t, doclingJSONTwoPages)

	pages, err := hocrPagesFromDoclingDocument(doc, 0)
	require.NoError(t, err)
	require.Len(t, pages, 2)

	assert.Equal(t, 1, pages[0].PageNumber)
	assert.Equal(t, 2, pages[1].PageNumber)

	// ApplyOCR sizes the output page from this box and does not rescale.
	assert.Equal(t, 595.0, pages[0].BBox.X2)
	assert.Equal(t, 842.0, pages[0].BBox.Y2)

	// Header, body text and the one table cell with a box.
	assert.Len(t, pages[0].Paragraphs, 3)
	assert.Len(t, pages[1].Paragraphs, 1)

	var texts []string
	for _, word := range collectWords(pages[0]) {
		texts = append(texts, word.Text)
	}
	joined := strings.Join(texts, " ")
	assert.Contains(t, joined, "Invoice")
	assert.Contains(t, joined, "Dear Sir")
	assert.Contains(t, joined, "Item")
	assert.NotContains(t, joined, "no box", "a table cell without geometry must not be placed")
}

func TestHOCRPagesConvertBottomLeftOrigin(t *testing.T) {
	doc := parseDoclingJSON(t, doclingJSONTwoPages)

	pages, err := hocrPagesFromDoclingDocument(doc, 0)
	require.NoError(t, err)

	header := pages[0].Paragraphs[0]
	// t=800 from the bottom of an 842pt page is 42pt from the top.
	assert.InDelta(t, 42.0, header.BBox.Y1, 0.001)
	assert.InDelta(t, 62.0, header.BBox.Y2, 0.001)
	assert.InDelta(t, 70.0, header.BBox.X1, 0.001)
	assert.InDelta(t, 200.0, header.BBox.X2, 0.001)
}

func TestHOCRPagesConvertTopLeftOrigin(t *testing.T) {
	raw := `{
      "pages": {"1": {"page_no": 1, "size": {"width": 600.0, "height": 800.0}}},
      "texts": [{"label": "text", "text": "Header line",
        "prov": [{"page_no": 1, "bbox": {"l": 10.0, "t": 20.0, "r": 110.0, "b": 32.0, "coord_origin": "TOPLEFT"}}]}]
    }`
	doc := parseDoclingJSON(t, raw)

	pages, err := hocrPagesFromDoclingDocument(doc, 0)
	require.NoError(t, err)
	require.Len(t, pages, 1)

	box := pages[0].Paragraphs[0].BBox
	assert.InDelta(t, 20.0, box.Y1, 0.001)
	assert.InDelta(t, 32.0, box.Y2, 0.001)
}

func TestHOCRPagesForcePageNumber(t *testing.T) {
	raw := `{
      "pages": {"1": {"page_no": 1, "size": {"width": 595.0, "height": 842.0}}},
      "texts": [{"label": "text", "text": "Page seven",
        "prov": [{"page_no": 1, "bbox": {"l": 70.0, "t": 800.0, "r": 300.0, "b": 788.0, "coord_origin": "BOTTOMLEFT"}}]}]
    }`
	doc := parseDoclingJSON(t, raw)

	// Docling numbers a single-page payload 1, so the caller's number wins.
	pages, err := hocrPagesFromDoclingDocument(doc, 7)
	require.NoError(t, err)
	require.Len(t, pages, 1)
	assert.Equal(t, 7, pages[0].PageNumber)
	require.Len(t, pages[0].Paragraphs, 1)
	assert.NotEmpty(t, pages[0].Paragraphs[0].Lines)
}

func TestHOCRPagesWithoutGeometry(t *testing.T) {
	_, err := hocrPagesFromDoclingDocument(&doclingDocument{}, 0)
	assert.Error(t, err)

	_, err = hocrPagesFromDoclingDocument(nil, 0)
	assert.Error(t, err)
}

func TestBuildParagraphWordsStayInsideBox(t *testing.T) {
	box := hocr.NewBoundingBox(50, 100, 450, 160)
	counter := 0

	paragraph, ok := buildParagraph(box, strings.Repeat("sample text ", 40), &counter)
	require.True(t, ok)
	require.NotEmpty(t, paragraph.Lines)

	for _, line := range paragraph.Lines {
		assert.GreaterOrEqual(t, line.BBox.Y1, box.Y1-0.001)
		assert.LessOrEqual(t, line.BBox.Y2, box.Y2+0.001)
		for _, word := range line.Words {
			assert.GreaterOrEqual(t, word.BBox.X1, box.X1-0.001)
			assert.LessOrEqual(t, word.BBox.X2, box.X2+0.001)
			assert.Greater(t, word.BBox.X2, word.BBox.X1)
		}
	}
}

func TestBuildParagraphKeepsEveryWord(t *testing.T) {
	text := "The invoice is payable in full by 15 December 2026 without deduction"
	counter := 0

	paragraph, ok := buildParagraph(hocr.NewBoundingBox(0, 0, 300, 40), text, &counter)
	require.True(t, ok)

	var got []string
	for _, line := range paragraph.Lines {
		for _, word := range line.Words {
			got = append(got, word.Text)
		}
	}
	assert.Equal(t, strings.Fields(text), got)
}

func TestBuildParagraphRejectsDegenerateInput(t *testing.T) {
	counter := 0

	_, ok := buildParagraph(hocr.NewBoundingBox(10, 10, 10, 40), "Text", &counter)
	assert.False(t, ok, "zero width must be rejected")

	_, ok = buildParagraph(hocr.NewBoundingBox(10, 10, 100, 40), "   ", &counter)
	assert.False(t, ok, "blank text must be rejected")

	assert.Equal(t, 0, counter)
}

func TestSplitIntoLinesEstimatesPlausibleLineCount(t *testing.T) {
	// One line of text in a one-line box.
	single := splitIntoLines(strings.Fields("Invoice number 2026-0815"), 400, 12)
	assert.Len(t, single, 1)

	// A tall box with much text must not collapse into a single line.
	many := splitIntoLines(strings.Fields(strings.Repeat("Wort ", 200)), 400, 120)
	assert.Greater(t, len(many), 1)
	assert.LessOrEqual(t, len(many), int(math.Round(120/minLineHeight)))
}

// TestLayoutWordsCapsOversizedBoxes covers the contents-entry case: the box
// spans the dot leader, the text does not.
func TestLayoutWordsCapsOversizedBoxes(t *testing.T) {
	lineHeight := 12.0
	words := layoutWords([]string{"3.", "Architecture.", "5"}, 63, 450, 190, lineHeight, 1, 1)
	require.Len(t, words, 3)

	for _, word := range words {
		perChar := (word.BBox.X2 - word.BBox.X1) / float64(len([]rune(word.Text)))
		assert.LessOrEqual(t, perChar, lineHeight*maxCharWidthRatio+0.001,
			"word %q is %.1f pt wide for %d characters", word.Text, word.BBox.X2-word.BBox.X1, len(word.Text))
	}

	// Words run left to right without overlapping.
	assert.Equal(t, 63.0, words[0].BBox.X1)
	for i := 1; i < len(words); i++ {
		assert.GreaterOrEqual(t, words[i].BBox.X1, words[i-1].BBox.X2)
	}
}

// TestLayoutWordsFillsDenseLines: text that fills the box keeps the width.
func TestLayoutWordsFillsDenseLines(t *testing.T) {
	text := strings.Fields("A considerable number of documents arrives here every single working day")
	words := layoutWords(text, 63, 450, 190, 12, 1, 1)
	require.NotEmpty(t, words)

	last := words[len(words)-1]
	assert.Greater(t, last.BBox.X2, 63+450*0.8, "a dense line should still span most of the box")
	assert.LessOrEqual(t, last.BBox.X2, 63+450+0.001, "and must not run past it")
}
