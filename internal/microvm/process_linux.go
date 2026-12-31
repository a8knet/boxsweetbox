//go:build linux && amd64

package microvm

import (
	"os"
	"strconv"
	"strings"
)

// processStart returns the Linux process start-time field from /proc.
func processStart(pid int) string {
	data, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
	if err != nil {
		return ""
	}
	text := string(data)
	closeParen := strings.LastIndex(text, ")")
	if closeParen < 0 || closeParen+2 >= len(text) {
		return ""
	}
	fields := strings.Fields(text[closeParen+2:])
	// Field 22 in /proc/pid/stat is field 20 after the closing parenthesis.
	if len(fields) <= 19 {
		return ""
	}
	return fields[19]
}
