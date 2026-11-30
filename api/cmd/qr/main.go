// Command qr reads one line of text (the admin enrol link) from standard input and prints it as a QR code made of
// block characters, so the founder can scan it with a phone from the Terminal. The text comes from stdin, not argv, so
// the one-time token never shows in the process list, and it is never written to a file or a log. It makes no network
// calls. Used by infra/admin-invite.sh.
package main

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"strings"

	"rsc.io/qr"
)

// quiet is the blank border around the code, in modules. The spec asks for 4; 2 scans fine on phones and keeps the
// code small on screen.
const quiet = 2

// maxInput bounds what is read from stdin; an enrol link is about 150 bytes.
const maxInput = 2048

// The CLIs in api/cmd are terminal tools, not CloudWatch sources, so they may log the "err" key; request-path code
// logs error kinds only (see logErrorKind in internal/httpapi).
func main() {
	text, err := readText(os.Stdin)
	if err != nil {
		slog.Error("qr: could not read the link from stdin", "event", "cli.qr_failed", "err", err)
		os.Exit(1)
	}
	if err := render(os.Stdout, text); err != nil {
		// The error never includes the text.
		slog.Error("qr: could not make the QR code", "event", "cli.qr_failed", "err", err)
		os.Exit(1)
	}
}

// readText returns the first non-empty line of r, trimmed.
func readText(r io.Reader) (string, error) {
	sc := bufio.NewScanner(io.LimitReader(r, maxInput))
	for sc.Scan() {
		if t := strings.TrimSpace(sc.Text()); t != "" {
			return t, nil
		}
	}
	if err := sc.Err(); err != nil {
		return "", err
	}
	return "", errors.New("no input")
}

// matrix encodes text as a QR code and returns its modules, true for dark. Error correction level L keeps the code
// small, since a phone camera a foot from the screen needs little redundancy.
func matrix(text string) ([][]bool, error) {
	code, err := qr.Encode(text, qr.L)
	if err != nil {
		return nil, err
	}
	m := make([][]bool, code.Size)
	for y := range m {
		m[y] = make([]bool, code.Size)
		for x := range m[y] {
			m[y][x] = code.Black(x, y)
		}
	}
	return m, nil
}

// render prints text as a QR code, two module rows per line with half blocks, black on white so it scans on any
// terminal theme. Every line ends with a colour reset.
func render(w io.Writer, text string) error {
	m, err := matrix(text)
	if err != nil {
		return err
	}
	size := len(m)
	dark := func(x, y int) bool {
		x, y = x-quiet, y-quiet
		return x >= 0 && y >= 0 && x < size && y < size && m[y][x]
	}
	total := size + 2*quiet
	var b strings.Builder
	for y := 0; y < total; y += 2 {
		b.WriteString("\x1b[30;47m")
		for x := 0; x < total; x++ {
			top, bottom := dark(x, y), dark(x, y+1)
			switch {
			case top && bottom:
				b.WriteString("█")
			case top:
				b.WriteString("▀")
			case bottom:
				b.WriteString("▄")
			default:
				b.WriteString(" ")
			}
		}
		b.WriteString("\x1b[0m\n")
	}
	_, err = fmt.Fprint(w, b.String())
	return err
}
