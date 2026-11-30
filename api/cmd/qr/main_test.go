package main

import (
	"bytes"
	"strings"
	"testing"
)

const sample = "https://d111111abcdef8.cloudfront.net/#/admin/enrol?token=0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"

// finder reports whether the 7x7 finder pattern starts at (x0, y0): a dark ring, a light ring, a dark 3x3 centre.
func finder(m [][]bool, x0, y0 int) bool {
	for dy := 0; dy < 7; dy++ {
		for dx := 0; dx < 7; dx++ {
			edge := dx == 0 || dx == 6 || dy == 0 || dy == 6
			centre := dx >= 2 && dx <= 4 && dy >= 2 && dy <= 4
			if m[y0+dy][x0+dx] != (edge || centre) {
				return false
			}
		}
	}
	return true
}

func TestMatrixHasQRStructure(t *testing.T) {
	m, err := matrix(sample)
	if err != nil {
		t.Fatal(err)
	}
	n := len(m)
	// Versions 1 to 40 are 21 to 177 modules square, in steps of 4; this link needs a small one.
	if n < 29 || n > 90 || (n-21)%4 != 0 {
		t.Fatalf("size = %d", n)
	}
	for _, c := range [][2]int{{0, 0}, {n - 7, 0}, {0, n - 7}} {
		if !finder(m, c[0], c[1]) {
			t.Errorf("no finder pattern at %v", c)
		}
	}
	// The timing patterns alternate between the finders.
	for i := 8; i < n-8; i++ {
		if m[6][i] != (i%2 == 0) || m[i][6] != (i%2 == 0) {
			t.Fatalf("timing pattern broken at %d", i)
		}
	}
}

func TestMatrixIsDeterministicAndDependsOnText(t *testing.T) {
	a, _ := matrix(sample)
	b, _ := matrix(sample)
	c, _ := matrix(sample + "0")
	same := func(x, y [][]bool) bool {
		if len(x) != len(y) {
			return false
		}
		for i := range x {
			for j := range x[i] {
				if x[i][j] != y[i][j] {
					return false
				}
			}
		}
		return true
	}
	if !same(a, b) || same(a, c) {
		t.Fatal("matrix should be stable for the same text and differ for different text")
	}
}

func TestRenderUsesBlocksWithWhiteBackground(t *testing.T) {
	var out bytes.Buffer
	if err := render(&out, sample); err != nil {
		t.Fatal(err)
	}
	m, _ := matrix(sample)
	lines := strings.Split(strings.TrimSuffix(out.String(), "\n"), "\n")
	if want := (len(m) + 2*quiet + 1) / 2; len(lines) != want {
		t.Fatalf("lines = %d, want %d", len(lines), want)
	}
	for _, l := range lines {
		if !strings.HasPrefix(l, "\x1b[30;47m") || !strings.HasSuffix(l, "\x1b[0m") {
			t.Fatalf("line without colours: %q", l)
		}
		if !strings.ContainsAny(l, "█▀▄ ") {
			t.Fatalf("unexpected line %q", l)
		}
	}
	// The first two rows are the white quiet zone.
	if strings.ContainsAny(lines[0], "█▀▄") {
		t.Errorf("top border is not blank: %q", lines[0])
	}
	if strings.Contains(out.String(), "token=") {
		t.Error("the text must not be echoed")
	}
}

func TestReadTextTakesFirstLineFromStdin(t *testing.T) {
	got, err := readText(strings.NewReader("\n  " + sample + "  \nignored\n"))
	if err != nil || got != sample {
		t.Fatalf("got %q, %v", got, err)
	}
	if _, err := readText(strings.NewReader(" \n\n")); err == nil {
		t.Fatal("empty input should fail")
	}
}

func TestRenderRejectsTooMuchText(t *testing.T) {
	var out bytes.Buffer
	if err := render(&out, strings.Repeat("x", 5000)); err == nil {
		t.Fatal("expected an error for text beyond QR capacity")
	}
	if out.Len() != 0 {
		t.Fatal("nothing should be printed on error")
	}
}
