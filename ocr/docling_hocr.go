package ocr

import (
	"fmt"
	"math"
	"sort"
	"strings"

	"github.com/gardar/ocrchestra/pkg/hocr"
)

// Docling reports geometry only in its document JSON, one box per text item or
// table cell — docling-serve exposes no word-level cells. Word boxes are
// therefore reconstructed by splitting an item's box into lines and words.

// Glyph width relative to line height: avg is used to estimate line counts,
// max caps how wide a character may be drawn. Measured over 1748 word boxes of
// an office document: median 0.367, 99th percentile 0.497.
const (
	avgCharWidthRatio = 0.37
	maxCharWidthRatio = 0.5
)

// minLineHeight bounds the estimated line count, in points for PDF input.
const minLineHeight = 4.0

// doclingDocument is the subset of DoclingDocument that carries geometry.
type doclingDocument struct {
	Pages  map[string]doclingPage `json:"pages"`
	Texts  []doclingTextItem      `json:"texts"`
	Tables []doclingTableItem     `json:"tables"`
}

type doclingPage struct {
	PageNo int `json:"page_no"`
	Size   struct {
		Width  float64 `json:"width"`
		Height float64 `json:"height"`
	} `json:"size"`
}

type doclingTextItem struct {
	Label string            `json:"label"`
	Text  string            `json:"text"`
	Prov  []doclingProvItem `json:"prov"`
}

type doclingTableItem struct {
	Prov []doclingProvItem `json:"prov"`
	Data struct {
		TableCells []doclingTableCell `json:"table_cells"`
	} `json:"data"`
}

type doclingTableCell struct {
	Text string       `json:"text"`
	BBox *doclingBBox `json:"bbox"`
}

type doclingProvItem struct {
	PageNo int         `json:"page_no"`
	BBox   doclingBBox `json:"bbox"`
}

// doclingBBox is docling's bounding box; the origin is bottom left for PDF
// input and top left otherwise.
type doclingBBox struct {
	L           float64 `json:"l"`
	T           float64 `json:"t"`
	R           float64 `json:"r"`
	B           float64 `json:"b"`
	CoordOrigin string  `json:"coord_origin"`
}

// toTopLeft converts the box to hOCR coordinates: origin top left, y down.
func (b doclingBBox) toTopLeft(pageHeight float64) hocr.BoundingBox {
	x1, x2 := math.Min(b.L, b.R), math.Max(b.L, b.R)

	var y1, y2 float64
	if strings.EqualFold(b.CoordOrigin, "TOPLEFT") {
		y1, y2 = math.Min(b.T, b.B), math.Max(b.T, b.B)
	} else {
		// Measured from the bottom edge, so the larger value is the visual top.
		top, bottom := math.Max(b.T, b.B), math.Min(b.T, b.B)
		y1, y2 = pageHeight-top, pageHeight-bottom
	}

	return hocr.NewBoundingBox(x1, y1, x2, y2)
}

// hocrPagesFromDoclingDocument builds one hOCR page per docling page. A
// forcePageNumber above zero overrides docling's numbering, which restarts at
// 1 for every request, for single-page payloads.
func hocrPagesFromDoclingDocument(doc *doclingDocument, forcePageNumber int) ([]hocr.Page, error) {
	if doc == nil {
		return nil, fmt.Errorf("no docling document")
	}
	if len(doc.Pages) == 0 {
		return nil, fmt.Errorf("docling document carries no page geometry")
	}

	pages := make(map[int]*hocr.Page, len(doc.Pages))
	pageHeights := make(map[int]float64, len(doc.Pages))
	order := make([]int, 0, len(doc.Pages))

	for _, page := range doc.Pages {
		if page.Size.Width <= 0 || page.Size.Height <= 0 {
			continue
		}
		number := page.PageNo
		if forcePageNumber > 0 {
			number = forcePageNumber
		}
		if _, seen := pages[number]; seen {
			continue
		}
		pages[number] = &hocr.Page{
			ID:         fmt.Sprintf("page_%d", number),
			PageNumber: number,
			BBox:       hocr.NewBoundingBox(0, 0, page.Size.Width, page.Size.Height),
		}
		pageHeights[number] = page.Size.Height
		order = append(order, number)
	}

	if len(pages) == 0 {
		return nil, fmt.Errorf("docling document carries no usable page sizes")
	}
	sort.Ints(order)

	resolve := func(prov doclingProvItem) (*hocr.Page, float64, bool) {
		number := prov.PageNo
		if forcePageNumber > 0 {
			number = forcePageNumber
		}
		page, ok := pages[number]
		if !ok {
			return nil, 0, false
		}
		return page, pageHeights[number], true
	}

	counter := 0
	add := func(page *hocr.Page, box hocr.BoundingBox, text string) {
		paragraph, ok := buildParagraph(box, text, &counter)
		if ok {
			page.Paragraphs = append(page.Paragraphs, paragraph)
		}
	}

	for _, item := range doc.Texts {
		if strings.TrimSpace(item.Text) == "" {
			continue
		}
		for _, prov := range item.Prov {
			page, height, ok := resolve(prov)
			if !ok {
				continue
			}
			add(page, prov.BBox.toTopLeft(height), item.Text)
		}
	}

	// Cells without a box of their own are left to the plain-text content.
	for _, table := range doc.Tables {
		if len(table.Prov) == 0 {
			continue
		}
		page, height, ok := resolve(table.Prov[0])
		if !ok {
			continue
		}
		for _, cell := range table.Data.TableCells {
			if cell.BBox == nil || strings.TrimSpace(cell.Text) == "" {
				continue
			}
			add(page, cell.BBox.toTopLeft(height), cell.Text)
		}
	}

	result := make([]hocr.Page, 0, len(order))
	for _, number := range order {
		result = append(result, *pages[number])
	}
	return result, nil
}

// buildParagraph turns an item box and its text into an hOCR paragraph.
func buildParagraph(box hocr.BoundingBox, text string, counter *int) (hocr.Paragraph, bool) {
	width := box.X2 - box.X1
	height := box.Y2 - box.Y1
	words := strings.Fields(text)
	if width <= 0 || height <= 0 || len(words) == 0 {
		return hocr.Paragraph{}, false
	}

	*counter++
	paragraph := hocr.Paragraph{
		ID:   fmt.Sprintf("par_%d", *counter),
		BBox: box,
	}

	lines := splitIntoLines(words, width, height)
	lineHeight := height / float64(len(lines))

	for i, lineWords := range lines {
		top := box.Y1 + float64(i)*lineHeight
		line := hocr.Line{
			ID:   fmt.Sprintf("line_%d_%d", *counter, i+1),
			BBox: hocr.NewBoundingBox(box.X1, top, box.X2, top+lineHeight),
		}
		line.Words = layoutWords(lineWords, box.X1, width, top, lineHeight, *counter, i+1)
		paragraph.Lines = append(paragraph.Lines, line)
	}

	return paragraph, true
}

// splitIntoLines estimates how many lines the text occupies in the box and
// distributes the words over them, balanced by character count.
func splitIntoLines(words []string, width, height float64) [][]string {
	runes := 0
	for _, word := range words {
		runes += len([]rune(word)) + 1
	}

	// capacity(n) = n² * width / (avgCharWidthRatio * height), solved for runes.
	estimate := math.Sqrt(float64(runes) * avgCharWidthRatio * height / width)
	lineCount := int(math.Round(estimate))

	maxLines := int(height / minLineHeight)
	if maxLines < 1 {
		maxLines = 1
	}
	if lineCount > maxLines {
		lineCount = maxLines
	}
	if lineCount > len(words) {
		lineCount = len(words)
	}
	if lineCount < 1 {
		lineCount = 1
	}

	lines := make([][]string, 0, lineCount)
	perLine := float64(runes) / float64(lineCount)
	current := make([]string, 0, len(words)/lineCount+1)
	used := 0

	for _, word := range words {
		current = append(current, word)
		used += len([]rune(word)) + 1
		// Never leave fewer words than there are lines left to fill.
		remainingLines := lineCount - len(lines) - 1
		if remainingLines > 0 && float64(used) >= perLine {
			lines = append(lines, current)
			current = make([]string, 0, len(words)/lineCount+1)
			used = 0
		}
	}
	if len(current) > 0 {
		lines = append(lines, current)
	}

	return lines
}

// layoutWords places words along a line, each getting a share of the width
// proportional to its length, capped at maxCharWidthRatio. Without the cap a
// box wider than its text — a contents entry whose box spans the dot leader —
// would stretch its few words across the whole line, and the renderer, which
// sizes each word to fill its box, would draw them several times too large.
func layoutWords(words []string, left, width, top, lineHeight float64, parID, lineNo int) []hocr.Word {
	total := 0
	for _, word := range words {
		total += len([]rune(word)) + 1
	}
	if total == 0 {
		return nil
	}

	charWidth := width / float64(total)
	if max := lineHeight * maxCharWidthRatio; charWidth > max {
		charWidth = max
	}

	result := make([]hocr.Word, 0, len(words))
	cursor := left
	for i, word := range words {
		share := charWidth * float64(len([]rune(word)))
		result = append(result, hocr.Word{
			ID:   fmt.Sprintf("word_%d_%d_%d", parID, lineNo, i+1),
			Text: word,
			BBox: hocr.NewBoundingBox(cursor, top, cursor+share, top+lineHeight),
		})
		cursor += share + charWidth
	}
	return result
}
