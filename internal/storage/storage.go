// Package storage manages the shared directory that Wi-Fi Drop exposes.
//
// The store is intentionally flat: only top-level regular files with safe
// names are listed, served or accepted. Symbolic links, subdirectories and
// hidden files are ignored, and every name is validated and resolved inside
// the shared directory before it touches the filesystem.
package storage

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

const (
	// MaxNameBytes is the longest file name the store accepts. It leaves
	// room for a " (1234)" collision suffix inside common 255-byte limits.
	MaxNameBytes = 180

	// tempPattern names in-progress uploads. Leading dots are rejected by
	// ValidateName, so temporary files never appear in listings or downloads.
	tempPattern = ".wifi-drop-upload-*.part"

	// maxNameAttempts bounds the search for a free name when a file with the
	// same name already exists.
	maxNameAttempts = 9999
)

var (
	// ErrInvalidName is wrapped by every name-validation failure.
	ErrInvalidName = errors.New("storage: invalid file name")
	// ErrNotFound is returned when a file does not exist or is not servable.
	ErrNotFound = errors.New("storage: file not found")
	// ErrTooLarge is returned when an upload exceeds the configured limit.
	ErrTooLarge = errors.New("storage: file exceeds the maximum allowed size")
	// ErrBadLimit is returned when Save is called with a non-positive limit.
	ErrBadLimit = errors.New("storage: maximum size must be positive")
)

// InvalidNameError explains why a file name was rejected. It matches
// ErrInvalidName via errors.Is and errors.As.
type InvalidNameError struct {
	Reason string
}

func (e *InvalidNameError) Error() string { return "storage: invalid file name: " + e.Reason }

// Unwrap lets errors.Is(err, ErrInvalidName) succeed.
func (e *InvalidNameError) Unwrap() error { return ErrInvalidName }

// File describes one file in the shared directory.
type File struct {
	Name     string    `json:"name"`
	Size     int64     `json:"size"`
	Modified time.Time `json:"modified"`
}

// Store is a concurrency-safe view of a single shared directory.
type Store struct {
	root string

	// mu serializes the "pick a free name and move the finished upload into
	// place" step so concurrent uploads with the same name get distinct names.
	mu sync.Mutex
}

// New creates the shared directory if needed and returns a Store for it. The
// directory path is made absolute and all symlinks in it are resolved once,
// so later containment checks compare against a stable canonical path.
func New(dir string) (*Store, error) {
	if strings.TrimSpace(dir) == "" {
		return nil, errors.New("storage: directory must not be empty")
	}
	abs, err := filepath.Abs(dir)
	if err != nil {
		return nil, fmt.Errorf("storage: resolve directory %q: %w", dir, err)
	}
	// 0700 keeps the shared folder private to the user running wifi-drop.
	if err := os.MkdirAll(abs, 0o700); err != nil {
		return nil, fmt.Errorf("storage: create directory %q: %w", abs, err)
	}
	root, err := filepath.EvalSymlinks(abs)
	if err != nil {
		return nil, fmt.Errorf("storage: resolve directory links for %q: %w", abs, err)
	}
	info, err := os.Stat(root)
	if err != nil {
		return nil, fmt.Errorf("storage: inspect directory %q: %w", root, err)
	}
	if !info.IsDir() {
		return nil, fmt.Errorf("storage: %q is not a directory", root)
	}
	return &Store{root: root}, nil
}

// Root returns the absolute, symlink-resolved path of the shared directory.
func (s *Store) Root() string { return s.root }

// ValidateName reports whether name is safe to use as a file name in the
// shared directory. It rejects anything that is not a plain, portable,
// single-component file name.
func ValidateName(name string) error {
	invalid := func(format string, args ...any) error {
		return &InvalidNameError{Reason: fmt.Sprintf(format, args...)}
	}

	switch {
	case name == "":
		return invalid("the name is empty")
	case len(name) > MaxNameBytes:
		return invalid("the name is longer than %d bytes", MaxNameBytes)
	case name == "." || name == "..":
		return invalid("the name is reserved")
	case strings.HasPrefix(name, "."):
		return invalid("names cannot start with a dot")
	case strings.HasSuffix(name, " ") || strings.HasSuffix(name, "."):
		return invalid("names cannot end with a space or a dot")
	case !utf8.ValidString(name):
		return invalid("the name is not valid UTF-8")
	}

	for _, r := range name {
		switch {
		case r == '/' || r == '\\':
			return invalid("names cannot contain path separators")
		case r < 0x20 || r == 0x7f:
			return invalid("names cannot contain control characters")
		case strings.ContainsRune(`<>:"|?*`, r):
			return invalid(`names cannot contain any of < > : " | ? *`)
		}
	}

	// Device names that Windows reserves regardless of extension.
	base := name
	if i := strings.IndexByte(base, '.'); i >= 0 {
		base = base[:i]
	}
	switch strings.ToUpper(base) {
	case "CON", "PRN", "AUX", "NUL",
		"COM1", "COM2", "COM3", "COM4", "COM5", "COM6", "COM7", "COM8", "COM9",
		"LPT1", "LPT2", "LPT3", "LPT4", "LPT5", "LPT6", "LPT7", "LPT8", "LPT9":
		return invalid("the name is reserved on Windows")
	}
	return nil
}

// pathFor validates name and returns its absolute path inside the store.
// Validation plus the directory check guarantee the result cannot escape root.
func (s *Store) pathFor(name string) (string, error) {
	if err := ValidateName(name); err != nil {
		return "", err
	}
	if !filepath.IsLocal(name) {
		return "", &InvalidNameError{Reason: "the name is not a local file name"}
	}
	full := filepath.Join(s.root, name)
	if filepath.Dir(full) != s.root {
		return "", &InvalidNameError{Reason: "the name escapes the shared folder"}
	}
	return full, nil
}

// List returns the downloadable files, newest first. Entries that are not
// regular files (directories, symlinks, devices) and entries with names that
// are not valid are skipped, so temporary uploads never appear.
func (s *Store) List() ([]File, error) {
	entries, err := os.ReadDir(s.root)
	if err != nil {
		return nil, fmt.Errorf("storage: list directory: %w", err)
	}
	files := make([]File, 0, len(entries))
	for _, entry := range entries {
		if err := ValidateName(entry.Name()); err != nil {
			continue
		}
		// Info reports information about the link itself, never its target.
		info, err := entry.Info()
		if err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				continue // removed while we were listing
			}
			return nil, fmt.Errorf("storage: inspect %q: %w", entry.Name(), err)
		}
		if !info.Mode().IsRegular() {
			continue
		}
		files = append(files, File{
			Name:     entry.Name(),
			Size:     info.Size(),
			Modified: info.ModTime().UTC(),
		})
	}
	sort.Slice(files, func(i, j int) bool {
		if !files[i].Modified.Equal(files[j].Modified) {
			return files[i].Modified.After(files[j].Modified)
		}
		return files[i].Name < files[j].Name
	})
	return files, nil
}

// Open returns a read handle for the named file. Missing files, directories
// and symbolic links are all reported as ErrNotFound.
func (s *Store) Open(name string) (*os.File, File, error) {
	full, err := s.pathFor(name)
	if err != nil {
		return nil, File{}, err
	}
	info, err := os.Lstat(full)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, File{}, ErrNotFound
		}
		return nil, File{}, fmt.Errorf("storage: inspect %q: %w", name, err)
	}
	if !info.Mode().IsRegular() {
		return nil, File{}, ErrNotFound
	}
	f, err := os.Open(full)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, File{}, ErrNotFound
		}
		return nil, File{}, fmt.Errorf("storage: open %q: %w", name, err)
	}
	opened, err := f.Stat()
	if err != nil {
		f.Close()
		return nil, File{}, fmt.Errorf("storage: inspect opened %q: %w", name, err)
	}
	if !opened.Mode().IsRegular() {
		f.Close()
		return nil, File{}, ErrNotFound
	}
	return f, File{Name: name, Size: opened.Size(), Modified: opened.ModTime().UTC()}, nil
}

// Save streams r into the shared directory as name, never reading more than
// maxBytes+1 bytes and never buffering the whole upload in memory.
//
// The data is written to a hidden temporary file first and moved into place
// only after it has been fully written and flushed to disk. If a file with
// the requested name already exists, a numbered variant such as "photo (1).jpg"
// is chosen instead, so an upload never overwrites existing data. The returned
// File carries the final name.
func (s *Store) Save(r io.Reader, name string, maxBytes int64) (File, error) {
	if r == nil {
		return File{}, errors.New("storage: nil reader")
	}
	if maxBytes <= 0 || maxBytes > math.MaxInt64/2 {
		return File{}, ErrBadLimit
	}
	if err := ValidateName(name); err != nil {
		return File{}, err
	}

	tmp, err := os.CreateTemp(s.root, tempPattern)
	if err != nil {
		return File{}, fmt.Errorf("storage: create temporary file: %w", err)
	}
	tmpPath := tmp.Name()
	committed := false
	defer func() {
		if !committed {
			tmp.Close()
			os.Remove(tmpPath)
		}
	}()

	written, err := io.Copy(tmp, io.LimitReader(r, maxBytes+1))
	if err != nil {
		return File{}, fmt.Errorf("storage: write upload: %w", err)
	}
	if written > maxBytes {
		return File{}, ErrTooLarge
	}
	if err := tmp.Sync(); err != nil {
		return File{}, fmt.Errorf("storage: sync upload: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return File{}, fmt.Errorf("storage: close upload: %w", err)
	}

	dest, err := s.commit(tmpPath, name)
	if err != nil {
		return File{}, err
	}
	committed = true

	info, err := os.Lstat(dest)
	if err != nil {
		return File{}, fmt.Errorf("storage: inspect saved file: %w", err)
	}
	return File{Name: filepath.Base(dest), Size: written, Modified: info.ModTime().UTC()}, nil
}

// commit moves a finished temporary file to a free name derived from name.
func (s *Store) commit(tmpPath, name string) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	for attempt := 0; attempt <= maxNameAttempts; attempt++ {
		candidate := name
		if attempt > 0 {
			candidate = numberedName(name, attempt)
		}
		dest := filepath.Join(s.root, candidate)

		_, err := os.Lstat(dest)
		switch {
		case err == nil:
			continue // taken; try the next suffix
		case errors.Is(err, fs.ErrNotExist):
			if err := os.Rename(tmpPath, dest); err != nil {
				return "", fmt.Errorf("storage: finalize upload: %w", err)
			}
			return dest, nil
		default:
			return "", fmt.Errorf("storage: inspect %q: %w", candidate, err)
		}
	}
	return "", fmt.Errorf("storage: no free file name for %q after %d attempts", name, maxNameAttempts)
}

// numberedName inserts " (n)" before the extension of name and shortens the
// result if necessary so it still satisfies ValidateName.
func numberedName(name string, n int) string {
	ext := filepath.Ext(name)
	base := strings.TrimSuffix(name, ext)
	suffix := fmt.Sprintf(" (%d)", n)

	tooLong := func() bool { return len(base)+len(suffix)+len(ext) > MaxNameBytes }
	for tooLong() && base != "" {
		base = trimLastRune(base)
	}
	for tooLong() && len(ext) > 1 {
		ext = trimLastRune(ext)
	}
	return base + suffix + ext
}

func trimLastRune(s string) string {
	_, size := utf8.DecodeLastRuneInString(s)
	if size <= 0 {
		return ""
	}
	return s[:len(s)-size]
}
