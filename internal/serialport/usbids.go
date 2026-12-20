package serialport

import (
	"strconv"
	"strings"
)

// parseUSBIDs reads VID_xxxx and PID_yyyy out of an Enum key name, with
// either separator ("VID_303A&PID_1001", "VID_0403+PID_6001+A12B").
func parseUSBIDs(key string) (vid, pid uint16, ok bool) {
	upper := strings.ToUpper(key)
	read := func(tag string) (uint16, bool) {
		i := strings.Index(upper, tag)
		if i < 0 || len(upper) < i+len(tag)+4 {
			return 0, false
		}
		v, err := strconv.ParseUint(upper[i+len(tag):i+len(tag)+4], 16, 16)
		return uint16(v), err == nil
	}
	vid, ok1 := read("VID_")
	pid, ok2 := read("PID_")
	return vid, pid, ok1 && ok2
}
