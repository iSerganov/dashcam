package main

import (
	"bytes"
	"encoding/json"
	"io"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/iSerganov/dashcam/internal/event"
)

const colorReset = "\x1b[0m"

// levelColor is the colour of each level in a terminal; LOW stays plain.
var levelColor = map[event.Level]string{
	event.LevelCritical: "\x1b[1;31m",
	event.LevelHigh:     "\x1b[1;33m",
	event.LevelMedium:   "\x1b[33m",
	event.LevelInfo:     "\x1b[2m",
}

type column struct {
	name  string
	right bool
}

type cell struct {
	text  string
	color string
}

// A table lines its columns up by the text people see: padding is counted in runes and added
// before colour, since text/tabwriter would count colour codes as width.
type table struct {
	cols []column
	rows [][]cell
}

func (t *table) write(w io.Writer, color bool) error {
	header := make([]cell, len(t.cols))
	for i, c := range t.cols {
		header[i] = cell{text: c.name}
	}
	rows := append([][]cell{header}, t.rows...)
	widths := make([]int, len(t.cols))
	for _, row := range rows {
		for i, c := range row {
			widths[i] = max(widths[i], utf8.RuneCountInString(c.text))
		}
	}
	var b strings.Builder
	for _, row := range rows {
		t.writeRow(&b, row, widths, color)
	}
	_, err := io.WriteString(w, b.String())
	return err
}

// writeRow pads each cell to its column's width, two spaces apart, and leaves no trailing space.
func (t *table) writeRow(b *strings.Builder, row []cell, widths []int, color bool) {
	parts := make([]string, len(row))
	for i, c := range row {
		pad := strings.Repeat(" ", widths[i]-utf8.RuneCountInString(c.text))
		text := c.text
		if color && c.color != "" {
			text = c.color + text + colorReset
		}
		if t.cols[i].right {
			parts[i] = pad + text
		} else {
			parts[i] = text + pad
		}
	}
	b.WriteString(strings.TrimRight(strings.Join(parts, "  "), " "))
	b.WriteString("\n")
}

// writeJSON writes items as one indented JSON array, or with ndjson as one object per line.
func writeJSON[T any](w io.Writer, format output, items []T) error {
	j := &jsonWriter{w: w, format: format}
	for _, item := range items {
		if err := j.write(item); err != nil {
			return err
		}
	}
	return j.close()
}

// A jsonWriter writes each item as it comes, so a long list never sits in memory: as elements of
// one indented JSON array, or with ndjson as one object per line.
type jsonWriter struct {
	w      io.Writer
	format output
	n      int
}

func (j *jsonWriter) write(item any) error {
	var b bytes.Buffer
	switch {
	case j.format == outputNDJSON:
	case j.n == 0:
		b.WriteString("[\n  ")
	default:
		b.WriteString(",\n  ")
	}
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	if j.format == outputJSON {
		enc.SetIndent("  ", "  ")
	}
	if err := enc.Encode(item); err != nil {
		return err
	}
	if j.format == outputJSON {
		b.Truncate(b.Len() - 1)
	}
	j.n++
	_, err := j.w.Write(b.Bytes())
	return err
}

// close ends the JSON array; an ndjson stream needs no end.
func (j *jsonWriter) close() error {
	if j.format == outputNDJSON {
		return nil
	}
	end := "\n]\n"
	if j.n == 0 {
		end = "[]\n"
	}
	_, err := io.WriteString(j.w, end)
	return err
}

// tilde shows a path under the viewer's home as ~/….
func (e env) tilde(path string) string {
	if rest, ok := strings.CutPrefix(path, e.home); ok && e.home != "" && (rest == "" || rest[0] == '/') {
		return "~" + rest
	}
	return path
}

// timeLayout is how a table shows times: the clock alone when every time is today, with the
// month and day when some are not, and with the year when some are not this year.
func (e env) timeLayout(times []time.Time, clock string) string {
	now := e.now().In(e.loc)
	layout := clock
	for _, t := range times {
		t = t.In(e.loc)
		switch {
		case t.Year() != now.Year():
			return "2006-01-02 15:04"
		case t.YearDay() != now.YearDay():
			layout = "01-02 15:04"
		}
	}
	return layout
}

// thousands writes a count with a comma between each group of three digits.
func thousands(n int) string {
	s := strconv.Itoa(n)
	for i := len(s) - 3; i > 0; i -= 3 {
		s = s[:i] + "," + s[i:]
	}
	return s
}
