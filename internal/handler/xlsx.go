package handler

import (
	"archive/zip"
	"bytes"
	"encoding/xml"
	"fmt"
	"io"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

// A small writer for one plain Excel sheet: a heading row that stays in view,
// real numbers and dates (so they sort, filter and add up), and a total under
// the columns that have one. Just enough for the yearly files (YearFiles.go);
// a library for it would be a dependency to keep up to date.

// A sheetCol is one column. total: the amounts under it are added up.
type sheetCol struct {
	name  string
	total bool
}

// The styles of xlsxStyles, by their place in it.
const (
	styleText = iota
	styleHead
	styleMoney
	styleDate
	styleTotal
	styleTotalMoney
)

const xlsxStyles = `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>
<styleSheet xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main"><numFmts count="1"><numFmt numFmtId="164" formatCode="dd/mm/yyyy"/></numFmts><fonts count="3"><font><sz val="11"/><name val="Arial"/></font><font><b/><sz val="11"/><color rgb="FFFFFFFF"/><name val="Arial"/></font><font><b/><sz val="11"/><name val="Arial"/></font></fonts><fills count="3"><fill><patternFill patternType="none"/></fill><fill><patternFill patternType="gray125"/></fill><fill><patternFill patternType="solid"><fgColor rgb="FF1F2A4D"/></patternFill></fill></fills><borders count="1"><border/></borders><cellStyleXfs count="1"><xf/></cellStyleXfs><cellXfs count="6"><xf/><xf fontId="1" fillId="2" applyFont="1" applyFill="1"/><xf numFmtId="3" applyNumberFormat="1"/><xf numFmtId="164" applyNumberFormat="1"/><xf fontId="2" applyFont="1"/><xf numFmtId="3" fontId="2" applyNumberFormat="1" applyFont="1"/></cellXfs></styleSheet>`

const xlsxTypes = `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>
<Types xmlns="http://schemas.openxmlformats.org/package/2006/content-types"><Default Extension="rels" ContentType="application/vnd.openxmlformats-package.relationships+xml"/><Default Extension="xml" ContentType="application/xml"/><Override PartName="/xl/workbook.xml" ContentType="application/vnd.openxmlformats-officedocument.spreadsheetml.sheet.main+xml"/><Override PartName="/xl/worksheets/sheet1.xml" ContentType="application/vnd.openxmlformats-officedocument.spreadsheetml.worksheet+xml"/><Override PartName="/xl/styles.xml" ContentType="application/vnd.openxmlformats-officedocument.spreadsheetml.styles+xml"/></Types>`

const xlsxRels = `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>
<Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships"><Relationship Id="rId1" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/officeDocument" Target="xl/workbook.xml"/></Relationships>`

const xlsxBookRels = `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>
<Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships"><Relationship Id="rId1" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/worksheet" Target="worksheets/sheet1.xml"/><Relationship Id="rId2" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/styles" Target="styles.xml"/></Relationships>`

// writeXLSX writes one sheet. A cell is a string, an int64 (an amount), a
// float64 (a quantity), a time.Time (a day) or nil (left empty).
func writeXLSX(w io.Writer, name string, cols []sheetCol, rows [][]any) error {
	var s strings.Builder
	s.WriteString(`<?xml version="1.0" encoding="UTF-8" standalone="yes"?>` + "\n" +
		`<worksheet xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main"><sheetViews><sheetView workbookViewId="0"><pane ySplit="1" topLeftCell="A2" activePane="bottomLeft" state="frozen"/></sheetView></sheetViews><cols>`)
	for i, c := range cols {
		width := utf8.RuneCountInString(c.name) + 4 // room for the filter's arrow
		for _, r := range rows {
			width = max(width, utf8.RuneCountInString(cellText(r[i]))+2)
		}
		if c.total {
			width = max(width, 16)
		}
		fmt.Fprintf(&s, `<col min="%d" max="%d" width="%d" customWidth="1"/>`, i+1, i+1, min(width, 48))
	}
	s.WriteString(`</cols><sheetData><row r="1">`)
	for i, c := range cols {
		textCell(&s, i, 1, styleHead, c.name)
	}
	s.WriteString(`</row>`)
	for n, r := range rows {
		at := n + 2
		fmt.Fprintf(&s, `<row r="%d">`, at)
		for i, v := range r {
			switch v := v.(type) {
			case string:
				if v != "" {
					textCell(&s, i, at, styleText, v)
				}
			case int64:
				fmt.Fprintf(&s, `<c r="%s%d" s="%d"><v>%d</v></c>`, colName(i), at, styleMoney, v)
			case float64:
				fmt.Fprintf(&s, `<c r="%s%d"><v>%s</v></c>`, colName(i), at, strconv.FormatFloat(v, 'f', -1, 64))
			case time.Time:
				// Excel counts days from 30 December 1899.
				day := time.Date(v.Year(), v.Month(), v.Day(), 0, 0, 0, 0, time.UTC)
				fmt.Fprintf(&s, `<c r="%s%d" s="%d"><v>%d</v></c>`, colName(i), at, styleDate, int(day.Sub(time.Date(1899, 12, 30, 0, 0, 0, 0, time.UTC)).Hours()/24))
			}
		}
		s.WriteString(`</row>`)
	}
	last := len(rows) + 1
	if total := totals(cols, rows); total != nil {
		at := last + 1
		fmt.Fprintf(&s, `<row r="%d">`, at)
		textCell(&s, 0, at, styleTotal, "TOTAL")
		for i, c := range cols {
			if c.total {
				fmt.Fprintf(&s, `<c r="%s%d" s="%d"><f>SUM(%s2:%s%d)</f><v>%d</v></c>`, colName(i), at, styleTotalMoney, colName(i), colName(i), last, total[i])
			}
		}
		s.WriteString(`</row>`)
	}
	fmt.Fprintf(&s, `</sheetData><autoFilter ref="A1:%s%d"/></worksheet>`, colName(len(cols)-1), last)

	book := `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>
<workbook xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main" xmlns:r="http://schemas.openxmlformats.org/officeDocument/2006/relationships"><sheets><sheet name="` + xmlText(name) + `" sheetId="1" r:id="rId1"/></sheets></workbook>`

	z := zip.NewWriter(w)
	for _, part := range []struct{ name, body string }{
		{"[Content_Types].xml", xlsxTypes},
		{"_rels/.rels", xlsxRels},
		{"xl/workbook.xml", book},
		{"xl/_rels/workbook.xml.rels", xlsxBookRels},
		{"xl/styles.xml", xlsxStyles},
		{"xl/worksheets/sheet1.xml", s.String()},
	} {
		f, err := z.Create(part.name)
		if err != nil {
			return err
		}
		if _, err := io.WriteString(f, part.body); err != nil {
			return err
		}
	}
	return z.Close()
}

// totals adds up the columns that want it; nil when none does, or there's
// nothing to add.
func totals(cols []sheetCol, rows [][]any) []int64 {
	sums, any := make([]int64, len(cols)), false
	for i, c := range cols {
		if !c.total || len(rows) == 0 {
			continue
		}
		any = true
		for _, r := range rows {
			if v, ok := r[i].(int64); ok {
				sums[i] += v
			}
		}
	}
	if !any {
		return nil
	}
	return sums
}

func textCell(s *strings.Builder, col, row, style int, v string) {
	fmt.Fprintf(s, `<c r="%s%d" s="%d" t="inlineStr"><is><t xml:space="preserve">%s</t></is></c>`, colName(col), row, style, xmlText(v))
}

// xmlText escapes a text, leaving out the control characters XML can't hold
// (one of them would make Excel refuse the whole file).
func xmlText(v string) string {
	var b bytes.Buffer
	xml.EscapeText(&b, []byte(strings.Map(func(r rune) rune {
		if r < 0x20 && r != '\n' && r != '\t' || r == utf8.RuneError {
			return -1
		}
		return r
	}, v)))
	return b.String()
}

// colName is a column's letters: A, B, … Z, AA.
func colName(i int) string {
	if i >= 26 {
		return colName(i/26-1) + colName(i%26)
	}
	return string(rune('A' + i))
}

// cellText is a cell as plain text, for the CSV and for how wide a column is.
func cellText(v any) string {
	switch v := v.(type) {
	case string:
		return v
	case int64:
		return strconv.FormatInt(v, 10)
	case float64:
		return strconv.FormatFloat(v, 'f', -1, 64)
	case time.Time:
		return v.Format("2006-01-02")
	}
	return ""
}
