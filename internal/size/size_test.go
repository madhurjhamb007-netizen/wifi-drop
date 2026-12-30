package size

import "testing"

func TestParse(t *testing.T) {
	t.Parallel()

	tests := []struct {
		in   string
		want int64
	}{
		{"1", 1},
		{"4096", 4096},
		{"1B", 1},
		{"1 KB", 1024},
		{"512kb", 512 << 10},
		{"100MB", 100 << 20},
		{"100 MB", 100 << 20},
		{"100MiB", 100 << 20},
		{"1.5 GB", 3 << 29},
		{"2g", 2 << 30},
		{"1TB", 1 << 40},
		{"1,024 KB", 1 << 20},
	}
	for _, tt := range tests {
		got, err := Parse(tt.in)
		if err != nil {
			t.Errorf("Parse(%q) error = %v", tt.in, err)
			continue
		}
		if got != tt.want {
			t.Errorf("Parse(%q) = %d, want %d", tt.in, got, tt.want)
		}
	}
}

func TestParseRejectsInvalidInput(t *testing.T) {
	t.Parallel()

	for _, in := range []string{
		"", "   ", "abc", "MB", "-5MB", "0", "0MB", "1e3", "10XB", "1.2.3MB",
		"100000000000000000TB", "NaN", "Inf", ".", "10 MB extra", "10\tPB",
	} {
		if got, err := Parse(in); err == nil {
			t.Errorf("Parse(%q) = %d, want error", in, got)
		}
	}
}

func TestFormat(t *testing.T) {
	t.Parallel()

	tests := []struct {
		in   int64
		want string
	}{
		{0, "0 B"},
		{1, "1 B"},
		{1023, "1023 B"},
		{1024, "1 KB"},
		{1536, "1.50 KB"},
		{10 << 20, "10 MB"},
		{100 << 20, "100 MB"},
		{1<<30 + 1<<29, "1.50 GB"},
		{2 << 40, "2 TB"},
		{-5, "0 B"},
	}
	for _, tt := range tests {
		if got := Format(tt.in); got != tt.want {
			t.Errorf("Format(%d) = %q, want %q", tt.in, got, tt.want)
		}
	}
}
