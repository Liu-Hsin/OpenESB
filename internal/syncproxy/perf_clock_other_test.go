//go:build !windows

package syncproxy

import "time"

var perfClockStart = time.Now()

func perfNowNS() int64 { return time.Since(perfClockStart).Nanoseconds() }
