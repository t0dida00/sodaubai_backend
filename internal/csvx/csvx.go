// Package csvx writes CSV downloads for the admin: UTF-8 with a byte order
// mark (so spreadsheet apps read Vietnamese text right), a header line, and
// cells that a spreadsheet would run as a formula made inert.
package csvx

import (
	"encoding/csv"
	"log/slog"
	"mime"
	"net/http"
	"strings"
	"time"
)

// bom makes Excel read the file as UTF-8.
const bom = "\xef\xbb\xbf"

// FileName is an export's file name, "<section>_Export_dd-mm-yyyy-HH-mm.csv",
// at the time given (pass it in Vietnam time, post.InVietnam):
// FileName("BotAccounts", t) → "BotAccounts_Export_09-12-2026-17-45.csv". The
// frontend's own exports use the same format (src/lib/format.ts exportFileName).
func FileName(section string, at time.Time) string {
	return section + "_Export_" + at.Format("02-01-2006-15-04") + ".csv"
}

// Safe makes a cell inert in a spreadsheet: text starting with = + - @ (or a
// tab / carriage return before one) is a formula there, so it gets a leading
// apostrophe ("CSV injection"). Numbers such as "-5" are left as they are.
func Safe(cell string) string {
	if cell == "" {
		return cell
	}
	switch cell[0] {
	case '=', '+', '@', '\t', '\r':
		return "'" + cell
	case '-':
		if isNumber(cell[1:]) {
			return cell
		}
		return "'" + cell
	}
	return cell
}

func isNumber(s string) bool {
	if s == "" {
		return false
	}
	dot := false
	for _, r := range s {
		switch {
		case r >= '0' && r <= '9':
		case r == '.' && !dot:
			dot = true
		default:
			return false
		}
	}
	return true
}

// Write answers a CSV file named name (offered as a download): header, then
// rows, every cell through Safe.
func Write(w http.ResponseWriter, r *http.Request, logger *slog.Logger, name string, header []string, rows [][]string) {
	w.Header().Set("Content-Type", "text/csv; charset=utf-8")
	w.Header().Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": name}))
	w.Header().Set("Cache-Control", "no-store")
	if _, err := w.Write([]byte(bom)); err != nil {
		return
	}
	cw := csv.NewWriter(w)
	cw.UseCRLF = true
	if err := cw.Write(header); err != nil {
		return
	}
	for _, row := range rows {
		safe := make([]string, len(row))
		for i, c := range row {
			safe[i] = Safe(c)
		}
		if err := cw.Write(safe); err != nil {
			return
		}
	}
	cw.Flush()
	if err := cw.Error(); err != nil {
		logger.WarnContext(r.Context(), "csv write failed", "path", r.URL.Path, "err", strings.TrimSpace(err.Error()))
	}
}
