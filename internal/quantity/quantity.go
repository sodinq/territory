// Package quantity parses the short resource quantities used in manifests
// ("4", "1500m", "8Gi") into integers, at the edge where a bad value can still
// be reported against a field path.
package quantity

import (
	"fmt"
	"slices"
	"strconv"
	"strings"
)

var binarySuffixes = []struct {
	suffix string
	shift  uint
}{
	{"Ki", 10},
	{"Mi", 20},
	{"Gi", 30},
	{"Ti", 40},
	{"Pi", 50},
	{"Ei", 60},
}

var decimalSuffixes = []struct {
	suffix string
	mult   float64
}{
	{"k", 1e3}, {"K", 1e3},
	{"M", 1e6},
	{"G", 1e9},
	{"T", 1e12},
	{"P", 1e15},
}

func ParseBytes(s string) (int64, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return 0, fmt.Errorf("empty quantity")
	}
	for _, entry := range binarySuffixes {
		if suffix, ok := strings.CutSuffix(s, entry.suffix); ok {
			value, err := parsePositive(suffix, s)
			if err != nil {
				return 0, err
			}
			unit := int64(1) << entry.shift
			if value*float64(unit) > float64(int64(1)<<62) {
				return 0, fmt.Errorf("quantity %q overflows int64", s)
			}
			return int64(value * float64(unit)), nil
		}
	}
	for _, entry := range decimalSuffixes {
		if suffix, ok := strings.CutSuffix(s, entry.suffix); ok {
			value, err := parsePositive(suffix, s)
			if err != nil {
				return 0, err
			}
			if value*entry.mult > float64(int64(1)<<62) {
				return 0, fmt.Errorf("quantity %q overflows int64", s)
			}
			return int64(value * entry.mult), nil
		}
	}
	value, err := parsePositive(s, s)
	if err != nil {
		return 0, err
	}
	return int64(value), nil
}

func ParseMilliCPU(s string) (int64, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return 0, fmt.Errorf("empty quantity")
	}
	if milli, ok := strings.CutSuffix(s, "m"); ok {
		value, err := parsePositive(milli, s)
		if err != nil {
			return 0, err
		}
		return int64(value), nil
	}
	value, err := parsePositive(s, s)
	if err != nil {
		return 0, err
	}
	if value*1000 > float64(int64(1)<<62) {
		return 0, fmt.Errorf("quantity %q overflows int64", s)
	}
	return int64(value * 1000), nil
}

func parsePositive(number, original string) (float64, error) {
	value, err := strconv.ParseFloat(strings.TrimSpace(number), 64)
	if err != nil {
		return 0, fmt.Errorf("quantity %q: %w", original, err)
	}
	if value < 0 {
		return 0, fmt.Errorf("quantity %q: must not be negative", original)
	}
	return value, nil
}

func FormatBytes(n int64) string {
	if n <= 0 {
		return "0"
	}
	for _, binarySuffixe := range slices.Backward(binarySuffixes) {
		unit := int64(1) << binarySuffixe.shift
		if n%unit == 0 {
			return strconv.FormatInt(n/unit, 10) + binarySuffixe.suffix
		}
	}
	return strconv.FormatInt(n, 10)
}

func FormatMilliCPU(m int64) string {
	if m%1000 == 0 {
		return strconv.FormatInt(m/1000, 10)
	}
	return strconv.FormatInt(m, 10) + "m"
}
