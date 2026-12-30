// Command wifi-drop starts a small local web server that lets a phone on the
// same Wi-Fi network send files to, and download files from, this computer.
//
// Usage:
//
//	wifi-drop [flags]
//
// Run "wifi-drop -h" for the list of flags.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"

	"wifi-drop/internal/auth"
	"wifi-drop/internal/network"
	"wifi-drop/internal/qrcode"
	"wifi-drop/internal/server"
	"wifi-drop/internal/size"
	"wifi-drop/internal/storage"
	"wifi-drop/web"
)

const (
	defaultPort      = 8080
	defaultDir       = "./shared"
	defaultMaxUpload = "100MB"

	shutdownGrace = 10 * time.Second
)

type options struct {
	host      string
	port      int
	dir       string
	maxUpload string
	noQR      bool
	verbose   bool
}

func main() {
	if err := run(os.Args[1:], os.Stdout, os.Stderr); err != nil {
		fmt.Fprintln(os.Stderr, "wifi-drop:", err)
		os.Exit(1)
	}
}

func run(args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("wifi-drop", flag.ContinueOnError)
	fs.SetOutput(stderr)

	var opts options
	fs.StringVar(&opts.host, "host", "", "IPv4 address (or host name) to bind and share; default: auto-detected LAN address")
	fs.IntVar(&opts.port, "port", defaultPort, "TCP port to listen on (0 picks any free port)")
	fs.StringVar(&opts.dir, "dir", defaultDir, "shared directory: files here are downloadable and uploads land here")
	fs.StringVar(&opts.maxUpload, "max-upload", defaultMaxUpload, "maximum size per uploaded file, e.g. 100MB or 1.5GB")
	fs.BoolVar(&opts.noQR, "no-qr", false, "do not draw the QR code in the terminal")
	fs.BoolVar(&opts.verbose, "verbose", false, "log every request, including status polling")
	fs.Usage = func() {
		fmt.Fprintln(stderr, "Wi-Fi Drop shares files between this computer and your phone over local Wi-Fi.")
		fmt.Fprintln(stderr)
		fmt.Fprintln(stderr, "Usage:")
		fmt.Fprintln(stderr, "  wifi-drop [flags]")
		fmt.Fprintln(stderr)
		fmt.Fprintln(stderr, "Flags:")
		fs.PrintDefaults()
	}
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	if fs.NArg() > 0 {
		return fmt.Errorf("unexpected argument %q (run with -h for help)", fs.Arg(0))
	}
	if opts.port < 0 || opts.port > 65535 {
		return fmt.Errorf("-port must be between 1 and 65535 (or 0 for any free port), got %d", opts.port)
	}
	maxUploadBytes, err := size.Parse(opts.maxUpload)
	if err != nil {
		return fmt.Errorf("invalid -max-upload: %w", err)
	}
	if strings.TrimSpace(opts.dir) == "" {
		return errors.New("-dir must not be empty")
	}
	if strings.ContainsAny(opts.host, "/\\ ") {
		return fmt.Errorf("-host %q is not a valid address or host name", opts.host)
	}

	// Logging goes to stderr so the banner and QR code on stdout stay clean.
	level := slog.LevelInfo
	if opts.verbose {
		level = slog.LevelDebug
	}
	logger := slog.New(slog.NewTextHandler(stderr, &slog.HandlerOptions{Level: level}))

	// 1. Shared directory (created if missing, resolved to an absolute path).
	store, err := storage.New(opts.dir)
	if err != nil {
		return fmt.Errorf("prepare shared directory: %w", err)
	}

	// 2. Fresh random access token for this run.
	token, err := auth.Generate()
	if err != nil {
		return err
	}

	// 3. Work out where to listen and what address to advertise to phones.
	bindHost := opts.host
	advertiseHost := opts.host
	var candidates []network.Candidate
	detect := func() ([]network.Candidate, error) {
		if candidates != nil {
			return candidates, nil
		}
		found, err := network.Candidates()
		if err != nil {
			return nil, err
		}
		candidates = found
		return candidates, nil
	}

	switch {
	case advertiseHost == "":
		found, err := detect()
		if err != nil {
			return fmt.Errorf("detect local network address: %w", err)
		}
		if len(found) == 0 {
			return errors.New("no usable local IPv4 address found; pass -host <this-computer's-ip> (see README: Troubleshooting)")
		}
		advertiseHost = found[0].String()
		bindHost = advertiseHost
	case isUnspecified(advertiseHost):
		// Listening on all interfaces is useful, but 0.0.0.0 is not an
		// address a phone can open, so advertise the best LAN address.
		advertiseHost = "127.0.0.1"
		if found, err := detect(); err == nil && len(found) > 0 {
			advertiseHost = found[0].String()
		}
	}

	listenAddr := net.JoinHostPort(bindHost, strconv.Itoa(opts.port))
	listener, err := net.Listen("tcp", listenAddr)
	if err != nil {
		return fmt.Errorf("could not listen on %s: %w (try a different -port)", listenAddr, err)
	}
	defer listener.Close()

	tcpAddr, ok := listener.Addr().(*net.TCPAddr)
	if !ok {
		return fmt.Errorf("unexpected listener address %s", listener.Addr())
	}
	port := tcpAddr.Port
	listeningOn := net.JoinHostPort(bindHost, strconv.Itoa(port))

	// 4. HTTP handler and server with conservative timeouts. Uploads and
	// downloads extend their own deadlines inside the handlers.
	app, err := server.New(server.Config{
		Store:          store,
		Auth:           token,
		Assets:         web.FS(),
		MaxUploadBytes: maxUploadBytes,
		Logger:         logger,
	})
	if err != nil {
		return err
	}

	httpServer := &http.Server{
		Handler:           app,
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       60 * time.Second,
		WriteTimeout:      60 * time.Second,
		IdleTimeout:       120 * time.Second,
		MaxHeaderBytes:    64 << 10,
		ErrorLog:          slog.NewLogLogger(logger.Handler(), slog.LevelWarn),
	}

	// 5. Banner, QR code and URLs.
	phoneURL := qrcode.BuildURL(advertiseHost, port, token.String())
	baseURL := qrcode.BaseURL(advertiseHost, port)
	otherCandidates := otherAddresses(candidates, advertiseHost)

	if err := printBanner(stdout, banner{
		phoneURL:       phoneURL,
		baseURL:        baseURL,
		token:          token.String(),
		sharedDir:      store.Root(),
		maxUploadBytes: maxUploadBytes,
		listeningOn:    listeningOn,
		others:         otherCandidates,
		showQR:         !opts.noQR,
	}); err != nil {
		return fmt.Errorf("write start-up banner: %w", err)
	}

	// 6. Serve until interrupted, then shut down gracefully.
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	serveErr := make(chan error, 1)
	go func() {
		serveErr <- httpServer.Serve(listener)
	}()

	select {
	case err := <-serveErr:
		if err != nil && !errors.Is(err, http.ErrServerClosed) {
			return fmt.Errorf("server stopped unexpectedly: %w", err)
		}
		return nil
	case <-ctx.Done():
		// Restore default signal handling so a second Ctrl+C exits immediately.
		stop()
		fmt.Fprintln(stdout, "\n  Shutting down…")
		shutdownCtx, cancel := context.WithTimeout(context.Background(), shutdownGrace)
		defer cancel()
		if err := httpServer.Shutdown(shutdownCtx); err != nil {
			httpServer.Close()
			return fmt.Errorf("graceful shutdown timed out; open connections were closed: %w", err)
		}
		fmt.Fprintln(stdout, "  Wi-Fi Drop stopped.")
		return nil
	}
}

func isUnspecified(host string) bool {
	ip := net.ParseIP(host)
	return ip != nil && ip.IsUnspecified()
}

// otherAddresses lists the remaining detected addresses so the user can spot
// a better interface choice, for example when the default is a VPN adapter.
func otherAddresses(candidates []network.Candidate, chosen string) []string {
	var others []string
	for _, c := range candidates {
		if c.String() == chosen {
			continue
		}
		others = append(others, fmt.Sprintf("%s (%s)", c.String(), c.Interface))
	}
	return others
}

type banner struct {
	phoneURL       string
	baseURL        string
	token          string
	sharedDir      string
	maxUploadBytes int64
	listeningOn    string
	others         []string
	showQR         bool
}

func printBanner(w io.Writer, b banner) error {
	line := func(format string, args ...any) error {
		_, err := fmt.Fprintf(w, format+"\n", args...)
		return err
	}

	if err := line(""); err != nil {
		return err
	}
	if err := line("  Wi-Fi Drop  ·  file sharing over your local Wi-Fi"); err != nil {
		return err
	}
	if err := line(""); err != nil {
		return err
	}

	if b.showQR {
		if err := line("  Scan this QR code with your phone's camera:"); err != nil {
			return err
		}
		if err := line(""); err != nil {
			return err
		}
		if err := qrcode.WriteTerminal(w, b.phoneURL); err != nil {
			return err
		}
	} else {
		if err := line("  QR code hidden (-no-qr). Open the phone URL below instead."); err != nil {
			return err
		}
	}
	if err := line(""); err != nil {
		return err
	}

	if err := line("  Phone URL    %s", b.phoneURL); err != nil {
		return err
	}
	if err := line("  Base URL     %s  (enter token manually if needed)", b.baseURL); err != nil {
		return err
	}
	if err := line("  Access token %s", b.token); err != nil {
		return err
	}
	if err := line("  Shared dir   %s", b.sharedDir); err != nil {
		return err
	}
	if err := line("  Upload limit %s per file", size.Format(b.maxUploadBytes)); err != nil {
		return err
	}
	if err := line("  Listening on %s", b.listeningOn); err != nil {
		return err
	}

	if len(b.others) > 0 {
		if err := line(""); err != nil {
			return err
		}
		if err := line("  Other addresses on this computer (pick one with -host if the default is wrong):"); err != nil {
			return err
		}
		for _, other := range b.others {
			if err := line("    %s", other); err != nil {
				return err
			}
		}
	}

	if err := line(""); err != nil {
		return err
	}
	if err := line("  The access token is random on every start and is required to open the interface."); err != nil {
		return err
	}
	if err := line("  Your phone must be on the same Wi-Fi network as this computer."); err != nil {
		return err
	}
	if err := line(""); err != nil {
		return err
	}
	if err := line("  ! Plain HTTP for trusted local networks only. Do not use it on public Wi-Fi or the internet."); err != nil {
		return err
	}
	if err := line(""); err != nil {
		return err
	}
	if err := line("  Press Ctrl+C to stop."); err != nil {
		return err
	}
	return line("")
}
