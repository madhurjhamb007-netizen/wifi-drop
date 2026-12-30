// Package qrcode builds the phone-facing Wi-Fi Drop URL and renders it as a
// QR code that can be scanned straight from the terminal.
package qrcode

import (
	"bytes"
	"errors"
	"io"
	"net"
	"net/url"
	"strconv"
	"strings"

	"github.com/mdp/qrterminal/v3"
)

// BuildURL returns the URL a phone should open. The access token is carried in
// the query string so that scanning the QR code signs the browser in.
func BuildURL(host string, port int, token string) string {
	u := url.URL{
		Scheme:   "http",
		Host:     net.JoinHostPort(host, strconv.Itoa(port)),
		Path:     "/",
		RawQuery: url.Values{"token": {token}}.Encode(),
	}
	return u.String()
}

// BaseURL returns the URL without the access token or a trailing slash.
func BaseURL(host string, port int) string {
	u := url.URL{
		Scheme: "http",
		Host:   net.JoinHostPort(host, strconv.Itoa(port)),
	}
	return u.String()
}

// Terminal cell sequences. Each cell is half a module tall (a lower half
// block "▄"), so two QR rows share one line of text. Foreground and
// background colours are set explicitly, which keeps the code scannable on
// both light and dark terminals.
const (
	ansiReset = "\x1b[0m"

	cellBlack    = "\x1b[40m\x1b[30m▄" + ansiReset  // top black, bottom black
	cellWhite    = "\x1b[107m\x1b[97m▄" + ansiReset // top white, bottom white
	cellBlackTop = "\x1b[40m\x1b[97m▄" + ansiReset  // top black, bottom white
	cellWhiteTop = "\x1b[107m\x1b[30m▄" + ansiReset // top white, bottom black
)

// terminalQuietZone is measured in modules and must stay even. Six modules is
// wider than the QR specification's minimum of four, which scans more
// reliably from a laptop screen.
const terminalQuietZone = 6

// WriteTerminal draws content as a QR code on w using compact half-block
// characters with explicit ANSI colours and a white quiet zone.
func WriteTerminal(w io.Writer, content string) error {
	if w == nil {
		return errors.New("qrcode: nil writer")
	}
	if content == "" {
		return errors.New("qrcode: empty content")
	}

	var buf bytes.Buffer
	cfg := qrterminal.Config{
		Level:          qrterminal.L,
		Writer:         &buf,
		HalfBlocks:     true,
		QuietZone:      terminalQuietZone,
		BlackChar:      cellBlack,
		WhiteChar:      cellWhite,
		BlackWhiteChar: cellBlackTop,
		WhiteBlackChar: cellWhiteTop,
	}
	qrterminal.GenerateWithConfig(content, cfg)

	// With an even quiet zone qrterminal finishes with a half-white,
	// half-black line: it already sits below a full quiet zone, so without
	// this trim it shows up as a stray dark underline under the code.
	trimTrailingArtifact(&buf)

	_, err := w.Write(buf.Bytes())
	return err
}

// trimTrailingArtifact removes a final line made only of cellWhiteTop cells
// (white on top, black underneath).
func trimTrailingArtifact(buf *bytes.Buffer) {
	out := buf.String()
	lines := strings.Split(strings.TrimSuffix(out, "\n"), "\n")
	if len(lines) < 2 {
		return
	}
	last := lines[len(lines)-1]
	if last == "" || strings.Trim(last, cellWhiteTop) != "" {
		return
	}
	trimmed := strings.Join(lines[:len(lines)-1], "\n") + "\n"
	buf.Reset()
	buf.WriteString(trimmed)
}
