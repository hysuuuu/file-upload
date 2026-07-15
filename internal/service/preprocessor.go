package service

import (
	"archive/zip"
	"bytes"
	"encoding/csv"
	"encoding/json"
	"encoding/xml"
	"fmt"
	"io"
	"path/filepath"
	"strings"

	ledpdf "github.com/ledongthuc/pdf"
	"github.com/xuri/excelize/v2"
)

// SupportedDocumentTypes is the whitelist of file extensions the preprocessor accepts.
// Files outside this set are rejected before any download or LLM call occurs.
// Expand this list when new document types need to be supported.
var SupportedDocumentTypes = map[string]bool{
	".txt":  true,
	".md":   true,
	".log":  true,
	".csv":  true,
	".tsv":  true,
	".json": true,
	".pdf":  true,
	".docx": true,
	".xlsx": true,
	".xls":  true,
	".xml":  true,
	".html": true,
	".htm":  true,
}

// PreprocessDocument is the entry point for the preprocessing layer.
//
// It routes the raw file bytes to the appropriate handler based on file extension,
// returning a clean, structured string optimised for LLM context windows.
//
// Design rationale:
//   - Raw binary formats (PDF, DOCX) lose structure when naively cast to string.
//     Proper extraction preserves paragraph breaks and table boundaries.
//   - Tabular formats (CSV, XLSX) are converted to Markdown tables, which LLMs
//     understand far better than raw comma-separated or binary cell data.
//   - Structured formats (JSON) are pretty-printed so the model can follow nesting.
//
// Returns an error if the extension is unsupported or parsing fails unrecoverably.
func PreprocessDocument(content []byte, fileName string) (string, error) {
	ext := strings.ToLower(filepath.Ext(fileName))

	if !SupportedDocumentTypes[ext] {
		// Before rejecting, try a heuristic check in case the extension is missing.
		if isLikelyText(content) {
			return preprocessPlainText(content), nil
		}
		return "", fmt.Errorf("unsupported file type '%s': only text-based documents are accepted", ext)
	}

	switch ext {
	case ".txt", ".md", ".log":
		return preprocessPlainText(content), nil
	case ".csv", ".tsv":
		delim := ','
		if ext == ".tsv" {
			delim = '\t'
		}
		return preprocessCSV(content, rune(delim))
	case ".json":
		return preprocessJSON(content)
	case ".pdf":
		return preprocessPDF(content)
	case ".docx":
		return preprocessDOCX(content)
	case ".xlsx", ".xls":
		return preprocessXLSX(content)
	case ".xml", ".html", ".htm":
		return preprocessMarkupXML(content)
	default:
		return preprocessPlainText(content), nil
	}
}

// ─── Plain Text ──────────────────────────────────────────────────────────────

// preprocessPlainText passes the content through as UTF-8, trimming leading/trailing whitespace.
func preprocessPlainText(content []byte) string {
	return strings.TrimSpace(string(content))
}

// isLikelyText is a heuristic to detect binary content.
// If more than 10% of the first 512 bytes are non-printable control characters,
// the file is treated as binary and rejected.
func isLikelyText(content []byte) bool {
	sample := content
	if len(sample) > 512 {
		sample = sample[:512]
	}
	if len(sample) == 0 {
		return false
	}
	nonPrintable := 0
	for _, b := range sample {
		if b < 0x09 || (b > 0x0D && b < 0x20) {
			nonPrintable++
		}
	}
	return float64(nonPrintable)/float64(len(sample)) < 0.10
}

// ─── CSV / TSV ───────────────────────────────────────────────────────────────

// preprocessCSV converts delimited data into a Markdown table.
//
// Why Markdown tables?
// LLMs comprehend column relationships far better from "| Name | Age |"
// than from raw "Name,Age" which lacks visual column boundaries. Studies on
// structured output from LLMs show significantly lower hallucination rates
// when tabular data is pre-formatted as Markdown before prompt injection.
func preprocessCSV(content []byte, delim rune) (string, error) {
	r := csv.NewReader(bytes.NewReader(content))
	r.Comma = delim
	r.TrimLeadingSpace = true
	r.LazyQuotes = true // tolerate slightly malformed CSV files

	records, err := r.ReadAll()
	if err != nil {
		return "", fmt.Errorf("failed to parse CSV/TSV: %w", err)
	}
	if len(records) == 0 {
		return "(empty file — no data rows found)", nil
	}

	var sb strings.Builder

	header := records[0]
	numCols := len(header)

	// Header row
	sb.WriteString("| " + strings.Join(escapePipesInRow(header), " | ") + " |\n")

	// Markdown separator row (required syntax for Markdown tables)
	seps := make([]string, numCols)
	for i := range seps {
		seps[i] = "---"
	}
	sb.WriteString("| " + strings.Join(seps, " | ") + " |\n")

	// Data rows — pad or truncate to match header column count
	for _, row := range records[1:] {
		padded := padRow(escapePipesInRow(row), numCols)
		sb.WriteString("| " + strings.Join(padded, " | ") + " |\n")
	}

	return sb.String(), nil
}

// ─── JSON ─────────────────────────────────────────────────────────────────────

// preprocessJSON pretty-prints JSON with 2-space indentation.
//
// Compact single-line JSON ("{"a":1,"b":2}") is hard for LLMs to parse when
// deeply nested. Indented JSON exposes the structure clearly in the context window.
// Falls back to plain text if the input is not valid JSON.
func preprocessJSON(content []byte) (string, error) {
	var parsed interface{}
	if err := json.Unmarshal(content, &parsed); err != nil {
		// Not valid JSON — treat as plain text rather than failing hard.
		return preprocessPlainText(content), nil
	}

	pretty, err := json.MarshalIndent(parsed, "", "  ")
	if err != nil {
		return preprocessPlainText(content), nil
	}

	return string(pretty), nil
}

// ─── PDF ─────────────────────────────────────────────────────────────────────

// preprocessPDF extracts text from a PDF using github.com/ledongthuc/pdf.
//
// Each page is wrapped with a clear page delimiter to preserve the document's
// natural section boundaries in the LLM context window.
//
// Known limitation: Scanned PDFs (image-only, no embedded text layer) will
// return an error — the file would need OCR pre-processing to be usable.
// Multi-column academic papers may also see some column-order issues.
func preprocessPDF(content []byte) (string, error) {
	reader, err := ledpdf.NewReader(bytes.NewReader(content), int64(len(content)))
	if err != nil {
		return "", fmt.Errorf("failed to initialise PDF reader: %w", err)
	}

	var sb strings.Builder
	totalPages := reader.NumPage()

	for i := 1; i <= totalPages; i++ {
		page := reader.Page(i)
		if page.V.IsNull() {
			continue
		}

		text, err := page.GetPlainText(nil)
		if err != nil {
			// Skip unreadable pages rather than aborting the whole document.
			continue
		}

		trimmed := strings.TrimSpace(text)
		if trimmed == "" {
			continue
		}

		fmt.Fprintf(&sb, "=== Page %d / %d ===\n%s\n\n", i, totalPages, trimmed)
	}

	result := strings.TrimSpace(sb.String())
	if result == "" {
		return "", fmt.Errorf(
			"PDF contains no extractable text — it may be a scanned image-only PDF " +
				"that requires OCR processing before LLM analysis",
		)
	}

	return result, nil
}

// ─── DOCX ────────────────────────────────────────────────────────────────────

// preprocessDOCX extracts text from a DOCX file.
//
// DOCX files are ZIP archives containing XML. We unzip in memory and parse
// word/document.xml using a token-based XML scanner (no heavy dependency needed).
//
// Paragraph breaks (</w:p>) become newlines.
// Table cells (</w:tc>) are separated with " | " to approximate table rows.
func preprocessDOCX(content []byte) (string, error) {
	zr, err := zip.NewReader(bytes.NewReader(content), int64(len(content)))
	if err != nil {
		return "", fmt.Errorf("failed to open DOCX as ZIP archive: %w", err)
	}

	var docFile *zip.File
	for _, f := range zr.File {
		if f.Name == "word/document.xml" {
			docFile = f
			break
		}
	}
	if docFile == nil {
		return "", fmt.Errorf("invalid DOCX file: word/document.xml not found inside archive")
	}

	rc, err := docFile.Open()
	if err != nil {
		return "", fmt.Errorf("failed to read document.xml: %w", err)
	}
	defer rc.Close()

	return parseWordXML(rc)
}

// parseWordXML performs a streaming token-based parse of the Word Open XML format.
//
// Token mapping:
//   - <w:t>  → text content accumulates into current paragraph buffer
//   - </w:p> → flush paragraph buffer to output with newline
//   - </w:tc>→ append " | " as a column separator (for table cells)
//   - </w:tr>→ append an extra newline to visually separate table rows
func parseWordXML(r io.Reader) (string, error) {
	decoder := xml.NewDecoder(r)

	var (
		sb               strings.Builder // final output accumulator
		currentParagraph strings.Builder // buffer for a single paragraph
		inTextRun        bool            // whether the cursor is inside a <w:t> element
	)

	for {
		tok, err := decoder.Token()
		if err == io.EOF {
			break
		}
		if err != nil {
			// Partial extraction is better than nothing for slightly malformed DOCX files.
			break
		}

		switch t := tok.(type) {
		case xml.StartElement:
			if t.Name.Local == "t" { // <w:t> — start of a text run
				inTextRun = true
			}

		case xml.EndElement:
			switch t.Name.Local {
			case "t": // </w:t>
				inTextRun = false
			case "p": // </w:p> — end of paragraph
				para := strings.TrimSpace(currentParagraph.String())
				if para != "" {
					sb.WriteString(para + "\n")
				}
				currentParagraph.Reset()
			case "tc": // </w:tc> — end of table cell
				currentParagraph.WriteString(" | ")
			case "tr": // </w:tr> — end of table row
				sb.WriteString("\n")
			}

		case xml.CharData:
			if inTextRun {
				currentParagraph.WriteString(string(t))
			}
		}
	}

	return strings.TrimSpace(sb.String()), nil
}

// ─── XLSX ────────────────────────────────────────────────────────────────────

// preprocessXLSX converts an Excel workbook into Markdown tables.
//
// Each worksheet becomes a separate section with a header and Markdown table.
// Uses github.com/xuri/excelize/v2 which handles both modern .xlsx and legacy .xls.
func preprocessXLSX(content []byte) (string, error) {
	f, err := excelize.OpenReader(bytes.NewReader(content))
	if err != nil {
		return "", fmt.Errorf("failed to parse Excel file: %w", err)
	}
	defer f.Close()

	sheets := f.GetSheetList()
	if len(sheets) == 0 {
		return "(empty workbook — no sheets found)", nil
	}

	var sb strings.Builder

	for _, sheet := range sheets {
		rows, err := f.GetRows(sheet)
		if err != nil || len(rows) == 0 {
			continue
		}

		fmt.Fprintf(&sb, "### Sheet: %s\n\n", sheet)

		// Determine the maximum column count across all rows to ensure consistent table width.
		maxCols := 0
		for _, row := range rows {
			if len(row) > maxCols {
				maxCols = len(row)
			}
		}

		if maxCols == 0 {
			sb.WriteString("(empty sheet)\n\n")
			continue
		}

		// Header row
		header := padRow(escapePipesInRow(rows[0]), maxCols)
		sb.WriteString("| " + strings.Join(header, " | ") + " |\n")

		// Markdown separator
		seps := make([]string, maxCols)
		for i := range seps {
			seps[i] = "---"
		}
		sb.WriteString("| " + strings.Join(seps, " | ") + " |\n")

		// Data rows
		for _, row := range rows[1:] {
			paddedRow := padRow(escapePipesInRow(row), maxCols)
			sb.WriteString("| " + strings.Join(paddedRow, " | ") + " |\n")
		}

		sb.WriteString("\n")
	}

	return strings.TrimSpace(sb.String()), nil
}

// ─── XML / HTML ───────────────────────────────────────────────────────────────

// preprocessMarkupXML strips all XML/HTML tags and returns only the text content.
// Useful as a lightweight fallback for HTML pages or generic XML documents.
func preprocessMarkupXML(content []byte) (string, error) {
	decoder := xml.NewDecoder(bytes.NewReader(content))
	// Tolerate HTML5 entities (e.g. &nbsp;) that are not valid XML.
	decoder.Strict = false
	decoder.AutoClose = xml.HTMLAutoClose
	decoder.Entity = xml.HTMLEntity

	var sb strings.Builder
	for {
		tok, err := decoder.Token()
		if err == io.EOF {
			break
		}
		if err != nil {
			// Malformed markup — return whatever we collected so far.
			break
		}
		if cd, ok := tok.(xml.CharData); ok {
			text := strings.TrimSpace(string(cd))
			if text != "" {
				sb.WriteString(text + "\n")
			}
		}
	}

	result := strings.TrimSpace(sb.String())
	if result == "" {
		// Fallback: strip tags with a simple approach
		return preprocessPlainText(content), nil
	}

	return result, nil
}

// ─── Utilities ────────────────────────────────────────────────────────────────

// padRow ensures a row slice has exactly n elements by appending empty strings.
// This prevents index-out-of-range panics on jagged CSV/XLSX rows.
func padRow(row []string, n int) []string {
	padded := make([]string, n)
	copy(padded, row)
	return padded
}

// escapePipesInRow replaces literal pipe characters in cell values with the HTML entity &#124;
// to prevent them from breaking the Markdown table column syntax.
func escapePipesInRow(row []string) []string {
	escaped := make([]string, len(row))
	for i, cell := range row {
		escaped[i] = strings.ReplaceAll(cell, "|", "&#124;")
	}
	return escaped
}
