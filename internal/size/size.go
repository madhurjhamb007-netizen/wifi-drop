// Package size parses and formats human-readable byte sizes.
package size

import (
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"
)

// units are binary multiples, matching how file sizes are shown in the
// browser interface.
var units = []struct {
	suffix string
	value  int64
}{
	{"TB", 1 << 40},
	{"GB", 1 << 30},
	{"MB", 1 << 20},
	{"KB", 1 << 10},
	{"B", 1},
}

// MaxUpload is the largest upload limit accepted by Parse, to keep arithmetic
// (limit + 1) comfortably inside int64.
const MaxUpload = 1 << 50 // 1 PiB

// Parse converts a human-readable size such as "100MB", "1.5 GB" or "4096"
// into bytes. KB/MB/GB/TB are powers of 1024; KiB/MiB/GiB/TiB are accepted too.
func Parse(s string) (int64, error) {
	text := strings.TrimSpace(s)
	if text == "" {
		return 0, errors.New("size: empty value")
	}

	// Split the numeric prefix from the unit suffix.
	i := 0
	for i < len(text) && (text[i] >= '0' && text[i] <= '9' || text[i] == '.' || text[i] == ',') {
		i++
	}
	number := strings.ReplaceAll(text[:i], ",", "")
	unit := strings.ToUpper(strings.TrimSpace(text[i:]))

	if number == "" {
		return 0, fmt.Errorf("size: %q has no numeric value", s)
	}
	value, err := strconv.ParseFloat(number, 64)
	if err != nil || math.IsNaN(value) || math.IsInf(value, 0) {
		return 0, fmt.Errorf("size: invalid number in %q", s)
	}
	if value <= 0 {
		return 0, fmt.Errorf("size: %q must be greater than zero", s)
	}

	multiplier, ok := multiplierFor(unit)
	if !ok {
		return 0, fmt.Errorf("size: unknown unit %q (use B, KB, MB, GB or TB)", unit)
	}

	bytes := value * float64(multiplier)
	if bytes > float64(MaxUpload) {
		return 0, fmt.Errorf("size: %q is too large (maximum %s)", s, Format(MaxUpload))
	}
	if bytes < 1 {
		return 0, fmt.Errorf("size: %q is smaller than one byte", s)
	}
	return int64(bytes), nil
}

func multiplierFor(unit string) (int64, bool) {
	switch unit {
	case "", "B":
		return 1, true
	case "K", "KB", "KIB":
		return 1 << 10, true
	case "M", "MB", "MIB":
		return 1 << 20, true
	case "G", "GB", "GIB":
		return 1 << 30, true
	case "T", "TB", "TIB":
		return 1 << 40, true
	}
	return 0, false
}

// Format renders a byte count using binary units, for example "100 MB" or
// "1.5 GB". Whole numbers are shown without a decimal point.
func Format(n int64) string {
	if n < 0 {
		return "0 B"
	}
	for _, unit := range units {
		if n >= unit.value || unit.value == 1 {
			if unit.value == 1 {
				return fmt.Sprintf("%d B", n)
			}
			value := float64(n) / float64(unit.value)
			if value >= 100 || value == math.Trunc(value) {
				return fmt.Sprintf("%.0f %s", value, unit.suffix)
			}
			if value >= 10 {
				return fmt.Sprintf("%.1f %s", value, unit.suffix)
			}
			return fmt.Sprintf("%.2f %s", value, unit.suffix)
		}
	}
	return fmt.Sprintf("%d B", n)
}
