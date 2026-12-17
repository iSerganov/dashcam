package main

import (
	"bytes"
	"cmp"
	"encoding/json"
	"io"
	"net"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/iSerganov/dashcam/internal/event"
	"github.com/iSerganov/dashcam/internal/termcolor"
)

// The headings of the columns that the sessions, query and --group-by tables share.
const (
	colAgent = "AGENT"
	colModel = "MODEL"
)

// levelColor is the colour of each level in a terminal: the worse the level, the redder.
var levelColor = map[event.Level]string{
	event.LevelCritical: termcolor.Red,
	event.LevelHigh:     termcolor.Orange,
	event.LevelMedium:   termcolor.Yellow,
	event.LevelLow:      termcolor.Lime,
	event.LevelInfo:     termcolor.Green,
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
	return (&tableStream{w: w, color: color, cols: t.cols}).write(t.rows)
}

// A tableStream writes a table a few rows at a time, as tail gets them. The header goes out with
// the first rows. A column widens when a wider value comes, so the rows after it shift.
type tableStream struct {
	w       io.Writer
	color   bool
	cols    []column
	widths  []int
	started bool
}

func (t *tableStream) write(rows [][]cell) error {
	if !t.started {
		header := make([]cell, len(t.cols))
		for i, c := range t.cols {
			header[i] = cell{text: c.name, color: termcolor.Heading}
		}
		rows = append([][]cell{header}, rows...)
		t.widths = make([]int, len(t.cols))
		t.started = true
	}
	for _, row := range rows {
		for i, c := range row {
			t.widths[i] = max(t.widths[i], utf8.RuneCountInString(c.text))
		}
	}
	var b strings.Builder
	for _, row := range rows {
		t.writeRow(&b, row)
	}
	_, err := io.WriteString(t.w, b.String())
	return err
}

// writeRow pads each cell to its column's width, two spaces apart, and leaves no trailing space.
func (t *tableStream) writeRow(b *strings.Builder, row []cell) {
	parts := make([]string, len(row))
	for i, c := range row {
		pad := strings.Repeat(" ", t.widths[i]-utf8.RuneCountInString(c.text))
		text := termcolor.Paint(c.text, c.color, t.color)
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

// maxArgsWidth is the most columns a command line takes in a table; a longer one loses its middle.
const maxArgsWidth = 60

// what is the one-line digest of an event: the path a file event touched, with ×N after it when
// the event stands for N repeats and a write's sizes and lines, the size and remote end of a
// flow, or the command line of the other kinds, with how a process ended.
func (e env) what(ev *event.Event) string {
	switch {
	case ev.File != nil && strings.HasPrefix(string(ev.Kind), "file."):
		return joinDetails(e.filePath(ev), writeDigest(ev))
	case ev.Net != nil && strings.HasPrefix(string(ev.Kind), "net."):
		return netDigest(ev.Kind, ev.Net)
	}
	args := strings.Join(ev.Proc.Args, " ")
	if args == "" {
		args = e.tilde(ev.Proc.Exe)
	}
	written := ""
	if ev.Proc.WrittenInSession {
		written = "written in session"
	}
	return joinDetails(cutMiddle(args, maxArgsWidth), exitDigest(ev.Proc.Exit), written)
}

func (e env) filePath(ev *event.Event) string {
	switch {
	case ev.File.OldPath != "":
		return e.tilde(ev.File.OldPath) + " → " + e.tilde(ev.File.Path)
	case ev.Count > 1:
		return e.tilde(ev.File.Path) + " ×" + strconv.Itoa(ev.Count)
	}
	return e.tilde(ev.File.Path)
}

// writeDigest shows a write's size before and after, as "1.2 KiB → 1.4 KiB", and the lines it
// added and removed; "" for other events.
func writeDigest(ev *event.Event) string {
	f := ev.File
	if ev.Kind != event.KindFileWrite || f.Stat == nil {
		return ""
	}
	size := byteSize(f.Stat.Size)
	if f.SizeBefore != nil {
		size = byteSize(*f.SizeBefore) + " → " + size
	}
	return joinDetails(size, diffText(f.Diff))
}

// diffText shows the lines the file has added and removed against HEAD, as "+12 −3", with
// "about" before a lower bound, and marked when the file is new to git.
func diffText(d *event.Diff) string {
	if d == nil {
		return ""
	}
	s := "+" + strconv.Itoa(d.Added) + " −" + strconv.Itoa(d.Removed)
	if d.Approx {
		s = "about " + s
	}
	if d.Base == event.DiffUntracked {
		s += " untracked"
	}
	return s
}

// exitDigest shows how a process ended, as "exit 3 · 4.1 s · cpu 1.2 s"; "" when it has not.
func exitDigest(x *event.Exit) string {
	if x == nil {
		return ""
	}
	ended := ""
	switch {
	case x.Code != nil:
		ended = "exit " + strconv.Itoa(*x.Code)
	case x.Signal != 0:
		ended = "signal " + strconv.Itoa(x.Signal)
	}
	run, cpu := "", ""
	if x.RunMS > 0 {
		run = flowDuration(x.RunMS)
	}
	if x.CPUMS > 0 {
		cpu = "cpu " + flowDuration(x.CPUMS)
	}
	return joinDetails(ended, run, cpu)
}

// joinDetails joins the parts that are not empty with " · ".
func joinDetails(parts ...string) string {
	return strings.Join(slices.DeleteFunc(parts, func(p string) bool { return p == "" }), " · ")
}

// netDigest describes a flow: where it goes for a net.connect, with its bytes sent and received
// and its duration for a net.send, and the port for a net.listen.
func netDigest(kind event.Kind, n *event.Net) string {
	if kind == event.KindNetListen {
		return "listening on " + n.Proto + " port " + strconv.Itoa(n.LocalPort)
	}
	s := "→ " + cmp.Or(n.DNSName, net.JoinHostPort(n.RemoteIP, strconv.Itoa(n.RemotePort)))
	if n.DNSName == "" && n.TLSSNI != "" {
		// The client chose this name, so it is shown as a claim beside the address.
		s += " (SNI " + n.TLSSNI + ")"
	}
	if kind != event.KindNetConnect {
		s = "↑" + byteSize(n.BytesOut) + " ↓" + byteSize(n.BytesIn) + " " + s
		if n.DurationMS > 0 {
			s += " · " + flowDuration(n.DurationMS)
		}
	}
	if n.FirstSeen {
		s += " · first seen"
	}
	return s
}

// flowDuration writes a duration in seconds with one decimal under a minute, and in whole
// seconds above, such as 3.2 s or 2m5s.
func flowDuration(ms int64) string {
	d := time.Duration(ms) * time.Millisecond
	if d < time.Minute {
		return strconv.FormatFloat(d.Seconds(), 'f', 1, 64) + " s"
	}
	return d.Round(time.Second).String()
}

// cutMiddle shortens s to width runes by putting … in place of its middle.
func cutMiddle(s string, width int) string {
	r := []rune(s)
	if len(r) <= width {
		return s
	}
	head := (width - 1) / 2
	return string(r[:head]) + "…" + string(r[len(r)-(width-1-head):])
}

// byteSize writes a byte count in binary units with at most one decimal, such as 1.3 KiB or 20 GiB.
func byteSize(n int64) string {
	if n < 1024 {
		return strconv.FormatInt(n, 10) + " B"
	}
	v := float64(n) / 1024
	units := []string{"KiB", "MiB", "GiB", "TiB"}
	unit := 0
	for ; v >= 1023.95 && unit < len(units)-1; v /= 1024 {
		unit++
	}
	return strings.TrimSuffix(strconv.FormatFloat(v, 'f', 1, 64), ".0") + " " + units[unit]
}

// writeObject writes v as one indented JSON object, or with ndjson on one line.
func writeObject(w io.Writer, format output, v any) error {
	enc := json.NewEncoder(w)
	enc.SetEscapeHTML(false)
	if format == outputJSON {
		enc.SetIndent("", "  ")
	}
	return enc.Encode(v)
}

// A field is one labelled entry of a report such as dashcam status. A field with several values
// takes a line for each, and one with none is left out.
type field struct {
	label  string
	values []string
}

// writeFields writes each field's label and values, with the values lined up, and the labels in
// colour when color is true.
func writeFields(w io.Writer, fields []field, color bool) error {
	width := 0
	for _, f := range fields {
		width = max(width, utf8.RuneCountInString(f.label))
	}
	var b strings.Builder
	for _, f := range fields {
		label := f.label
		for _, v := range f.values {
			pad := strings.Repeat(" ", width+2-utf8.RuneCountInString(label))
			b.WriteString(termcolor.Paint(label, termcolor.Heading, color) + pad + v + "\n")
			label = ""
		}
	}
	_, err := io.WriteString(w, b.String())
	return err
}

// thousands writes a count with a comma between each group of three digits.
func thousands(n int) string {
	s := strconv.Itoa(n)
	for i := len(s) - 3; i > 0; i -= 3 {
		s = s[:i] + "," + s[i:]
	}
	return s
}
