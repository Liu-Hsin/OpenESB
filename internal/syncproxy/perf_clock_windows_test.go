//go:build windows

package syncproxy

import (
	"syscall"
	"unsafe"
)

var (
	perfKernel32 = syscall.NewLazyDLL("kernel32.dll")
	perfQPC      = perfKernel32.NewProc("QueryPerformanceCounter")
	perfQPF      = perfKernel32.NewProc("QueryPerformanceFrequency")
	perfFreqHz   = func() int64 {
		var freq int64
		perfQPF.Call(uintptr(unsafe.Pointer(&freq)))
		return freq
	}()
)

// perfNowNS returns a high-resolution monotonic timestamp using QPC so
// Windows system timer quantization (~0.5ms) does not distort sub-ms latency.
func perfNowNS() int64 {
	var counter int64
	perfQPC.Call(uintptr(unsafe.Pointer(&counter)))
	sec := counter / perfFreqHz
	rem := counter % perfFreqHz
	return sec*1_000_000_000 + rem*1_000_000_000/perfFreqHz
}
