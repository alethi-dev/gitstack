package config

import (
	"fmt"
	"strconv"
	"strings"
)

// byteSizeUnits maps the accepted (lowercased) size suffixes to their byte
// multipliers. Binary units only: "1K" and "1KiB" and "1KB" all mean 1024
// bytes. Mixing decimal (1000-based) and binary interpretations of "KB"
// would make a configured cap silently off by up to 10%, so everything is
// deliberately 1024-based and documented as such.
var byteSizeUnits = map[string]int64{
	"":    1,
	"b":   1,
	"k":   1 << 10,
	"kb":  1 << 10,
	"kib": 1 << 10,
	"m":   1 << 20,
	"mb":  1 << 20,
	"mib": 1 << 20,
	"g":   1 << 30,
	"gb":  1 << 30,
	"gib": 1 << 30,
	"t":   1 << 40,
	"tb":  1 << 40,
	"tib": 1 << 40,
}

// parseByteSize parses an operator-supplied byte size: a plain non-negative
// integer ("1073741824") or an integer with a binary unit suffix ("1GiB",
// "512M", "64 KB", case-insensitive). Empty means unset and returns 0. name
// is the environment variable, used to build actionable error messages.
func parseByteSize(name, value string) (int64, error) {
	v := strings.TrimSpace(value)
	if v == "" {
		return 0, nil
	}
	digits := v
	unit := ""
	if i := strings.IndexFunc(v, func(r rune) bool { return r < '0' || r > '9' }); i >= 0 {
		digits, unit = v[:i], strings.ToLower(strings.TrimSpace(v[i:]))
	}
	mult, ok := byteSizeUnits[unit]
	if !ok || digits == "" {
		return 0, fmt.Errorf("%s: cannot parse %q as a byte size (use bytes or a binary unit suffix, e.g. 1073741824, 1GiB, 512M)", name, value)
	}
	n, err := strconv.ParseInt(digits, 10, 64)
	if err != nil {
		return 0, fmt.Errorf("%s: cannot parse %q as a byte size: %w", name, value, err)
	}
	if mult > 1 && n > (1<<62)/mult {
		return 0, fmt.Errorf("%s: %q overflows an int64 byte count", name, value)
	}
	return n * mult, nil
}

// byteSizeOr is parseByteSize for a cap that defaults on: unset (or set
// but empty) is def, an explicit 0 turns the cap off.
func byteSizeOr(name, value string, def int64) (int64, error) {
	if strings.TrimSpace(value) == "" {
		return def, nil
	}
	return parseByteSize(name, value)
}

// countOr parses a count setting that defaults on: unset is def, 0 turns
// the cap off, a negative or non-number is an error naming the setting.
func countOr(name, value string, def int) (int, error) {
	v := strings.TrimSpace(value)
	if v == "" {
		return def, nil
	}
	n, err := strconv.Atoi(v)
	if err != nil || n < 0 {
		return 0, fmt.Errorf("%s: %q is not a count (0 turns the cap off)", name, value)
	}
	return n, nil
}
