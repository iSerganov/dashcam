// Package bytesize writes byte counts for people to read.
package bytesize

import (
	"strconv"
	"strings"
)

// Format writes a byte count in binary units with at most one decimal, such as 1.3 KiB or 20 GiB.
func Format(n int64) string {
	if n < 1024 {
		return strconv.FormatInt(n, 10) + " B"
	}
	v := float64(n) / 1024
	units := []string{"KiB", "MiB", "GiB", "TiB"}
	unit := 0
	for ; v >= 1023.95 && unit < len(units)-1; v /= 1024 {
		unit++
	}
	return strings.TrimSuffix(strconv.FormatFloat(v, 'f', 1, 64), ".0") + " " + units[unit]
}
