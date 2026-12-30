package storage

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"unicode/utf8"
)

func TestValidateNameAcceptsOrdinaryNames(t *testing.T) {
	t.Parallel()

	for _, name := range []string{
		"a",
		"notes.txt",
		"holiday photo (1).JPG",
		"report-final_v2.pdf",
		"résumé 2026.docx",
		"日本語のファイル.txt",
		"archive.tar.gz",
		"a..b", // dots inside a name are fine
		strings.Repeat("x", MaxNameBytes),
		"file (9999).txt",
	} {
		if err := ValidateName(name); err != nil {
			t.Errorf("ValidateName(%q) = %v, want nil", name, err)
		}
	}
}

func TestValidateNameRejectsDangerousNames(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
	}{
		{""},
		{"."},
		{".."},
		{"../evil.txt"},
		{"..\\evil.txt"},
		{"/etc/passwd"},
		{"a/b.txt"},
		{"a\\b.txt"},
		{"sub/"},
		{".hidden"},
		{".wifi-drop-upload-123.part"},
		{"trailing "},
		{"trailing."},
		{"bad\x00name"},
		{"line\nbreak"},
		{"tab\tname"},
		{"del\x7fchar"},
		{"less<than"},
		{"greater>than"},
		{"colon:name"},
		{"quote\"name"},
		{"pipe|name"},
		{"question?name"},
		{"star*name"},
		{"CON"},
		{"con.txt"},
		{"Prn"},
		{"aux.tar.gz"},
		{"NUL"},
		{"COM1"},
		{"com9.log"},
		{"LPT1"},
		{"lpt9.txt"},
		{string([]byte{0xff, 0xfe})},
		{strings.Repeat("x", MaxNameBytes+1)},
		{"é" + strings.Repeat("x", MaxNameBytes-1)}, // 181 bytes, 180 runes
	}
	for _, tt := range tests {
		err := ValidateName(tt.name)
		if err == nil {
			t.Errorf("ValidateName(%q) = nil, want error", tt.name)
			continue
		}
		if !errors.Is(err, ErrInvalidName) {
			t.Errorf("ValidateName(%q) error = %v, want ErrInvalidName", tt.name, err)
		}
		var invalid *InvalidNameError
		if !errors.As(err, &invalid) || invalid.Reason == "" {
			t.Errorf("ValidateName(%q) error has no reason: %v", tt.name, err)
		}
	}
}

func newTestStore(t *testing.T) *Store {
	t.Helper()
	store, err := New(t.TempDir())
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}
	return store
}

func save(t *testing.T, store *Store, name, content string, maxBytes int64) File {
	t.Helper()
	file, err := store.Save(strings.NewReader(content), name, maxBytes)
	if err != nil {
		t.Fatalf("Save(%q) error = %v", name, err)
	}
	return file
}

func dirNames(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("ReadDir(%q) error = %v", dir, err)
	}
	names := make([]string, 0, len(entries))
	for _, e := range entries {
		names = append(names, e.Name())
	}
	return names
}

func TestNewCreatesDirectoryAndResolvesRoot(t *testing.T) {
	t.Parallel()

	base := t.TempDir()
	target := filepath.Join(base, "a", "b", "shared")

	store, err := New(target)
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}
	info, err := os.Stat(target)
	if err != nil || !info.IsDir() {
		t.Fatalf("shared directory was not created: info=%v err=%v", info, err)
	}
	if !filepath.IsAbs(store.Root()) {
		t.Fatalf("Root() = %q, want absolute path", store.Root())
	}

	// A symlinked directory is resolved so containment checks stay canonical.
	link := filepath.Join(base, "link")
	if err := os.Symlink(target, link); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	viaLink, err := New(link)
	if err != nil {
		t.Fatalf("New(symlink) error = %v", err)
	}
	if viaLink.Root() != store.Root() {
		t.Fatalf("Root() via symlink = %q, want %q", viaLink.Root(), store.Root())
	}
}

func TestNewRejectsInvalidDirectories(t *testing.T) {
	t.Parallel()

	if _, err := New("   "); err == nil {
		t.Error("New(blank) error = nil, want error")
	}
	file := filepath.Join(t.TempDir(), "plain-file")
	if err := os.WriteFile(file, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := New(file); err == nil {
		t.Error("New(existing file) error = nil, want error")
	}
}

func TestSaveOpenListRoundTrip(t *testing.T) {
	t.Parallel()

	store := newTestStore(t)
	const limit = 1 << 20

	saved := save(t, store, "notes.txt", "hello world", limit)
	if saved.Name != "notes.txt" || saved.Size != 11 || saved.Modified.IsZero() {
		t.Fatalf("Save() = %+v, want notes.txt / 11 bytes / timestamp", saved)
	}

	// The file lives directly inside the shared directory.
	onDisk, err := os.ReadFile(filepath.Join(store.Root(), "notes.txt"))
	if err != nil || string(onDisk) != "hello world" {
		t.Fatalf("file on disk = %q, err = %v", onDisk, err)
	}

	empty := save(t, store, "empty.bin", "", limit)
	if empty.Size != 0 {
		t.Fatalf("empty upload size = %d, want 0", empty.Size)
	}

	file, meta, err := store.Open("notes.txt")
	if err != nil {
		t.Fatalf("Open() error = %v", err)
	}
	defer file.Close()
	got, err := io.ReadAll(file)
	if err != nil || string(got) != "hello world" {
		t.Fatalf("Open() read = %q, err = %v", got, err)
	}
	if meta.Size != 11 || meta.Name != "notes.txt" {
		t.Fatalf("Open() meta = %+v", meta)
	}

	files, err := store.List()
	if err != nil {
		t.Fatalf("List() error = %v", err)
	}
	if len(files) != 2 {
		t.Fatalf("List() returned %d files, want 2: %+v", len(files), files)
	}
	sizes := map[string]int64{}
	for _, f := range files {
		sizes[f.Name] = f.Size
	}
	if sizes["notes.txt"] != 11 || sizes["empty.bin"] != 0 {
		t.Fatalf("List() sizes = %v", sizes)
	}
}

func TestSaveRenamesInsteadOfOverwriting(t *testing.T) {
	t.Parallel()

	store := newTestStore(t)
	const limit = 1 << 20

	first := save(t, store, "photo.jpg", "original", limit)
	second := save(t, store, "photo.jpg", "second", limit)
	third := save(t, store, "photo.jpg", "third", limit)
	other := save(t, store, "photo (1).png", "different extension", limit)

	if first.Name != "photo.jpg" {
		t.Errorf("first name = %q, want photo.jpg", first.Name)
	}
	if second.Name != "photo (1).jpg" {
		t.Errorf("second name = %q, want photo (1).jpg", second.Name)
	}
	if third.Name != "photo (2).jpg" {
		t.Errorf("third name = %q, want photo (2).jpg", third.Name)
	}
	if other.Name != "photo (1).png" {
		t.Errorf("other name = %q, want photo (1).png", other.Name)
	}

	want := map[string]string{
		"photo.jpg":     "original",
		"photo (1).jpg": "second",
		"photo (2).jpg": "third",
		"photo (1).png": "different extension",
	}
	for name, content := range want {
		got, err := os.ReadFile(filepath.Join(store.Root(), name))
		if err != nil {
			t.Errorf("missing %q: %v", name, err)
			continue
		}
		if string(got) != content {
			t.Errorf("%q contains %q, want %q", name, got, content)
		}
	}
}

func TestSaveNumberedNamesStayValidAtLengthLimit(t *testing.T) {
	t.Parallel()

	store := newTestStore(t)
	const limit = 1 << 20

	longest := strings.Repeat("a", MaxNameBytes) // 180 bytes, no extension
	longestWithExt := strings.Repeat("b", MaxNameBytes-len(".txt")) + ".txt"

	cases := []struct {
		name string
		want string
	}{
		{longest, strings.Repeat("a", MaxNameBytes-len(" (1)")) + " (1)"},
		{longestWithExt, strings.Repeat("b", MaxNameBytes-len(".txt")-len(" (1)")) + " (1).txt"},
		// The base is shortened first, then the very long extension, so the
		// numbered name stays within MaxNameBytes.
		{"a." + strings.Repeat("c", MaxNameBytes-2), " (1)." + strings.Repeat("c", MaxNameBytes-len(" (1)."))},
	}
	for _, tc := range cases {
		if first := save(t, store, tc.name, "1", limit); first.Name != tc.name {
			t.Errorf("first save of %d-byte name = %q, want the original", len(tc.name), first.Name)
		}
		got := save(t, store, tc.name, "2", limit)
		if got.Name != tc.want {
			t.Errorf("renamed %d-byte name to %q (len %d), want %q (len %d)", len(tc.name), got.Name, len(got.Name), tc.want, len(tc.want))
		}
		if err := ValidateName(got.Name); err != nil {
			t.Errorf("renamed %q is not valid: %v", got.Name, err)
		}
		if !utf8.ValidString(got.Name) {
			t.Errorf("renamed %q is not valid UTF-8", got.Name)
		}
	}
}

func TestSaveEnforcesSizeLimitWithoutLeftovers(t *testing.T) {
	t.Parallel()

	store := newTestStore(t)
	const limit = 10

	if _, err := store.Save(strings.NewReader("0123456789"), "exact.bin", limit); err != nil {
		t.Fatalf("Save(exactly at limit) error = %v", err)
	}
	if _, err := store.Save(strings.NewReader("0123456789A"), "over.bin", limit); !errors.Is(err, ErrTooLarge) {
		t.Fatalf("Save(one byte over) error = %v, want ErrTooLarge", err)
	}
	// A reader much larger than the limit must not be consumed completely.
	huge := strings.NewReader(strings.Repeat("x", 10<<20))
	failing := &countingReader{r: huge}
	if _, err := store.Save(failing, "huge.bin", limit); !errors.Is(err, ErrTooLarge) {
		t.Fatalf("Save(huge) error = %v, want ErrTooLarge", err)
	}
	if failing.n > limit+1 {
		t.Fatalf("Save read %d bytes from the source, want at most %d", failing.n, limit+1)
	}

	want := []string{"exact.bin"}
	if got := dirNames(t, store.Root()); fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("shared directory contains %v, want %v (no temp files)", got, want)
	}
}

func TestSaveCleansUpOnReadError(t *testing.T) {
	t.Parallel()

	store := newTestStore(t)
	boom := errors.New("connection reset")
	if _, err := store.Save(io.MultiReader(strings.NewReader("partial"), &errReader{err: boom}), "broken.bin", 1024); !errors.Is(err, boom) {
		t.Fatalf("Save() error = %v, want wrapped %v", err, boom)
	}
	if names := dirNames(t, store.Root()); len(names) != 0 {
		t.Fatalf("shared directory contains %v after failed upload, want empty", names)
	}
	if files, err := store.List(); err != nil || len(files) != 0 {
		t.Fatalf("List() = %v, %v; want empty", files, err)
	}
}

func TestSaveRejectsBadInput(t *testing.T) {
	t.Parallel()

	store := newTestStore(t)
	if _, err := store.Save(nil, "a.txt", 10); err == nil {
		t.Error("Save(nil reader) error = nil, want error")
	}
	for _, limit := range []int64{0, -1, -1 << 62} {
		if _, err := store.Save(strings.NewReader("x"), "a.txt", limit); !errors.Is(err, ErrBadLimit) {
			t.Errorf("Save(limit=%d) error = %v, want ErrBadLimit", limit, err)
		}
	}
	if _, err := store.Save(strings.NewReader("x"), "../escape.txt", 10); !errors.Is(err, ErrInvalidName) {
		t.Errorf("Save(traversal name) error = %v, want ErrInvalidName", err)
	}
	if names := dirNames(t, store.Root()); len(names) != 0 {
		t.Fatalf("shared directory contains %v after rejected uploads, want empty", names)
	}
	parent := filepath.Dir(store.Root())
	if _, err := os.Stat(filepath.Join(parent, "escape.txt")); !os.IsNotExist(err) {
		t.Fatalf("file escaped the shared directory: %v", err)
	}
}

func TestListIgnoresUnsafeAndSpecialEntries(t *testing.T) {
	t.Parallel()

	store := newTestStore(t)
	save(t, store, "visible.txt", "ok", 1024)

	outside := filepath.Join(t.TempDir(), "secret.txt")
	if err := os.WriteFile(outside, []byte("top secret"), 0o600); err != nil {
		t.Fatal(err)
	}
	// Entries a hostile or messy filesystem might contain.
	if err := os.WriteFile(filepath.Join(store.Root(), ".wifi-drop-upload-abc.part"), []byte("partial"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(store.Root(), ".hidden"), []byte("hidden"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(store.Root(), "bad:name.txt"), []byte("colon"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(store.Root(), "subdir"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(store.Root(), "subdir", "nested.txt"), []byte("nested"), 0o600); err != nil {
		t.Fatal(err)
	}
	linkPath := filepath.Join(store.Root(), "link.txt")
	if err := os.Symlink(outside, linkPath); err != nil {
		t.Logf("symlinks unavailable, skipping symlink assertions: %v", err)
	}

	files, err := store.List()
	if err != nil {
		t.Fatalf("List() error = %v", err)
	}
	if len(files) != 1 || files[0].Name != "visible.txt" {
		t.Fatalf("List() = %+v, want only visible.txt", files)
	}

	// None of the hidden entries may be opened, including through a symlink.
	for _, name := range []string{
		".wifi-drop-upload-abc.part", ".hidden", "bad:name.txt", "subdir", "link.txt",
		"../secret.txt", "..", ".", "subdir/nested.txt", "",
	} {
		file, _, err := store.Open(name)
		if err == nil {
			file.Close()
			t.Errorf("Open(%q) succeeded, want error", name)
		}
		if errors.Is(err, ErrNotFound) || errors.Is(err, ErrInvalidName) {
			continue
		}
		if name == "link.txt" || name == "subdir" {
			continue // symlink/dir rejection is asserted below when available
		}
		t.Errorf("Open(%q) error = %v, want ErrNotFound or ErrInvalidName", name, err)
	}
	if _, _, err := store.Open("link.txt"); !errors.Is(err, ErrNotFound) {
		t.Errorf("Open(symlink) error = %v, want ErrNotFound", err)
	}
	if _, _, err := store.Open("subdir"); !errors.Is(err, ErrNotFound) {
		t.Errorf("Open(directory) error = %v, want ErrNotFound", err)
	}
	if _, _, err := store.Open("missing.txt"); !errors.Is(err, ErrNotFound) {
		t.Errorf("Open(missing) error = %v, want ErrNotFound", err)
	}
}

func TestConcurrentSavesWithSameNameGetUniqueFiles(t *testing.T) {
	t.Parallel()

	store := newTestStore(t)
	const workers = 24

	var wg sync.WaitGroup
	names := make(chan string, workers)
	errs := make(chan error, workers)
	start := make(chan struct{})

	for i := range workers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			content := fmt.Sprintf("upload-%02d", i)
			file, err := store.Save(strings.NewReader(content), "report.txt", 1024)
			if err != nil {
				errs <- err
				return
			}
			names <- file.Name
		}()
	}
	close(start)
	wg.Wait()
	close(names)
	close(errs)

	for err := range errs {
		t.Fatalf("concurrent Save() error = %v", err)
	}

	seen := make(map[string]struct{}, workers)
	for name := range names {
		if _, dup := seen[name]; dup {
			t.Fatalf("Save() returned duplicate name %q", name)
		}
		seen[name] = struct{}{}
		content, err := os.ReadFile(filepath.Join(store.Root(), name))
		if err != nil {
			t.Fatalf("saved file %q missing: %v", name, err)
		}
		if !bytes.HasPrefix(content, []byte("upload-")) {
			t.Errorf("saved file %q has unexpected content %q", name, content)
		}
	}
	if len(seen) != workers {
		t.Fatalf("got %d unique files, want %d", len(seen), workers)
	}
	if namesOnDisk := dirNames(t, store.Root()); len(namesOnDisk) != workers {
		t.Fatalf("directory holds %d entries, want %d: %v", len(namesOnDisk), workers, namesOnDisk)
	}
}

func TestConcurrentSaveListOpen(t *testing.T) {
	t.Parallel()

	store := newTestStore(t)
	const workers = 16

	var wg sync.WaitGroup
	errs := make(chan error, workers*3)
	for i := range workers {
		wg.Add(3)
		name := fmt.Sprintf("file-%02d.txt", i)
		content := strings.Repeat(string(rune('a'+i%26)), 100+i)

		go func() {
			defer wg.Done()
			if _, err := store.Save(strings.NewReader(content), name, 1<<20); err != nil {
				errs <- fmt.Errorf("save %s: %w", name, err)
			}
		}()
		go func() {
			defer wg.Done()
			for range 20 {
				if _, err := store.List(); err != nil {
					errs <- fmt.Errorf("list: %w", err)
					return
				}
			}
		}()
		go func() {
			defer wg.Done()
			for range 20 {
				f, _, err := store.Open(name)
				if errors.Is(err, ErrNotFound) {
					continue
				}
				if err != nil {
					errs <- fmt.Errorf("open %s: %w", name, err)
					return
				}
				_, _ = io.Copy(io.Discard, f)
				f.Close()
			}
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatalf("concurrent operation failed: %v", err)
	}
	files, err := store.List()
	if err != nil || len(files) != workers {
		t.Fatalf("List() after concurrency = %d files, err %v; want %d", len(files), err, workers)
	}
}

type errReader struct{ err error }

func (e *errReader) Read([]byte) (int, error) { return 0, e.err }

type countingReader struct {
	r io.Reader
	n int
}

func (c *countingReader) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	c.n += n
	return n, err
}
