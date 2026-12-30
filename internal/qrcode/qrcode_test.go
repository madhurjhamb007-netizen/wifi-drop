package qrcode

import (
	"bytes"
	"errors"
	"image"
	"image/color"
	"net/url"
	"strings"
	"testing"

	"github.com/makiuchi-d/gozxing"
	"github.com/makiuchi-d/gozxing/qrcode"
)

func TestBuildURL(t *testing.T) {
	t.Parallel()

	const token = "AbCdEfGhIjKlMnOpQrStUvWxYz0123456789-_AbCdE"
	tests := []struct {
		name string
		host string
		port int
		want string
	}{
		{"ipv4", "192.168.1.42", 8080, "http://192.168.1.42:8080/?token=" + token},
		{"localhost", "localhost", 3000, "http://localhost:3000/?token=" + token},
		{"ipv6 host gets brackets", "fd00::1", 8080, "http://[fd00::1]:8080/?token=" + token},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got := BuildURL(tt.host, tt.port, token)
			if got != tt.want {
				t.Fatalf("BuildURL(%q, %d) = %q, want %q", tt.host, tt.port, got, tt.want)
			}
			parsed, err := url.Parse(got)
			if err != nil {
				t.Fatalf("BuildURL produced an unparseable URL: %v", err)
			}
			if parsed.Scheme != "http" || parsed.Path != "/" || parsed.Query().Get("token") != token {
				t.Errorf("parsed URL = %+v, want http, /, token", parsed)
			}
			wantBase := strings.TrimSuffix(got, "/?token="+token)
			if base := BaseURL(tt.host, tt.port); base != wantBase {
				t.Errorf("BaseURL(%q, %d) = %q, want %q", tt.host, tt.port, base, wantBase)
			}
		})
	}
}

func TestBuildURLEscapesTheToken(t *testing.T) {
	t.Parallel()

	// Generated tokens are URL-safe, but BuildURL must not rely on that.
	got := BuildURL("10.0.0.5", 8080, "a b&c=d")
	parsed, err := url.Parse(got)
	if err != nil {
		t.Fatalf("url.Parse(%q): %v", got, err)
	}
	if parsed.Query().Get("token") != "a b&c=d" {
		t.Errorf("token round-trip = %q, want %q", parsed.Query().Get("token"), "a b&c=d")
	}
	if strings.Contains(got, "a b&c=d") {
		t.Errorf("URL %q contains unescaped token characters", got)
	}
}

func TestWriteTerminalRejectsBadInput(t *testing.T) {
	t.Parallel()

	if err := WriteTerminal(nil, "http://example.test/"); err == nil {
		t.Error("WriteTerminal(nil writer) = nil, want error")
	}
	var buf bytes.Buffer
	if err := WriteTerminal(&buf, ""); err == nil {
		t.Error("WriteTerminal(empty content) = nil, want error")
	}
	if buf.Len() != 0 {
		t.Errorf("WriteTerminal wrote %d bytes for empty content, want none", buf.Len())
	}
}

// TestTerminalQRCodeDecodesToURL renders a QR code exactly as the terminal
// prints it, parses the coloured half-block cells back into a bitmap, and
// decodes that bitmap with an independent QR reader. This proves the terminal
// output really contains the phone URL.
func TestTerminalQRCodeDecodesToURL(t *testing.T) {
	t.Parallel()

	token := "AbCdEfGhIjKlMnOpQrStUvWxYz0123456789-_AbCdE"
	content := BuildURL("192.168.1.42", 8080, token)

	var buf bytes.Buffer
	if err := WriteTerminal(&buf, content); err != nil {
		t.Fatalf("WriteTerminal() error = %v", err)
	}

	grid, err := parseTerminalQR(buf.String())
	if err != nil {
		t.Fatalf("terminal output is not a valid QR rendering: %v\n%s", err, stripANSI(buf.String()))
	}
	if len(grid) < 21 || len(grid[0]) < 21 {
		t.Fatalf("decoded grid is %dx%d, too small to be a QR code", len(grid[0]), len(grid))
	}

	// The grid must start with the finder pattern (7x7 dark square with a
	// light ring) once the quiet zone is skipped.
	origin := firstDarkRowCol(grid)
	if origin < 0 {
		t.Fatal("rendered QR code contains no dark modules")
	}
	if origin < 4 {
		t.Errorf("quiet zone is only %d modules; QR codes need at least 4", origin)
	}
	for dy := 0; dy < 7; dy++ {
		for dx := 0; dx < 7; dx++ {
			edge := dx == 0 || dx == 6 || dy == 0 || dy == 6
			center := dx >= 2 && dx <= 4 && dy >= 2 && dy <= 4
			dark := grid[origin+dy][origin+dx]
			if dark != (edge || center) {
				t.Fatalf("finder pattern wrong at (%d,%d): dark=%v, want %v", origin+dx, origin+dy, dark, edge || center)
			}
		}
	}
	// Half-block cells can round the bottom quiet zone by a module, but the
	// rendering must stay essentially square with no stray trailing line.
	if diff := len(grid) - len(grid[0]); diff < -1 || diff > 1 {
		t.Errorf("QR grid is %dx%d, want a square grid within one module", len(grid[0]), len(grid))
	}

	decoded, err := decodeQR(grid)
	if err != nil {
		t.Fatalf("QR reader could not decode the terminal output: %v\n%s", err, renderASCII(grid))
	}
	if decoded != content {
		t.Fatalf("QR code decodes to %q, want %q", decoded, content)
	}
}

// parseTerminalQR converts the ANSI half-block output of WriteTerminal back
// into a grid of modules. Each text line carries two module rows (upper and
// lower half of the "▄" cell).
func parseTerminalQR(out string) ([][]bool, error) {
	cells := map[string][2]bool{ // [top, bottom]; true means dark
		cellBlack:    {true, true},
		cellWhite:    {false, false},
		cellBlackTop: {true, false},
		cellWhiteTop: {false, true},
	}
	lines := strings.Split(strings.TrimRight(out, "\n"), "\n")
	if len(lines) < 10 {
		return nil, errors.New("too few lines")
	}

	var grid [][]bool
	width := 0
	for i, line := range lines {
		if line == "" {
			return nil, errors.New("blank line in QR output")
		}
		var top, bottom []bool
		rest := line
		for rest != "" {
			matched := false
			for seq, halves := range cells {
				if strings.HasPrefix(rest, seq) {
					top = append(top, halves[0])
					bottom = append(bottom, halves[1])
					rest = rest[len(seq):]
					matched = true
					break
				}
			}
			if !matched {
				return nil, errors.New("unexpected character sequence at line " + string(rune('0'+i%10)))
			}
		}
		if len(top) == 0 {
			return nil, errors.New("empty line in QR output")
		}
		if width == 0 {
			width = len(top)
		} else if len(top) != width {
			return nil, errors.New("rows have different widths")
		}
		grid = append(grid, top, bottom)
	}
	return grid, nil
}

func firstDarkRowCol(grid [][]bool) int {
	for i := 0; i < len(grid) && i < len(grid[0]); i++ {
		if grid[i][i] {
			return i
		}
	}
	return -1
}

func decodeQR(grid [][]bool) (string, error) {
	const scale = 4
	const border = 4 // extra white border so the reader sees a full quiet zone
	size := len(grid[0])
	img := image.NewGray(image.Rect(0, 0, (size+2*border)*scale, (len(grid)+2*border)*scale))
	for i := range img.Pix {
		img.Pix[i] = 0xff
	}
	for y, row := range grid {
		for x, dark := range row {
			if !dark {
				continue
			}
			for dy := 0; dy < scale; dy++ {
				for dx := 0; dx < scale; dx++ {
					img.SetGray((x+border)*scale+dx, (y+border)*scale+dy, color.Gray{Y: 0})
				}
			}
		}
	}

	bitmap, err := gozxing.NewBinaryBitmapFromImage(img)
	if err != nil {
		return "", err
	}
	result, err := qrcode.NewQRCodeReader().Decode(bitmap, nil)
	if err != nil {
		return "", err
	}
	return result.GetText(), nil
}

var ansiPattern = []string{"\x1b[40m", "\x1b[30m", "\x1b[47m", "\x1b[37m", "\x1b[107m", "\x1b[97m", "\x1b[0m"}

func stripANSI(s string) string {
	for _, code := range ansiPattern {
		s = strings.ReplaceAll(s, code, "")
	}
	return s
}

func renderASCII(grid [][]bool) string {
	var b strings.Builder
	for _, row := range grid {
		for _, dark := range row {
			if dark {
				b.WriteString("##")
			} else {
				b.WriteString("  ")
			}
		}
		b.WriteByte('\n')
	}
	return b.String()
}
