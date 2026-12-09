//go:build windows

package tts

import (
	"context"
	"os/exec"
	"runtime"
	"syscall"
	"time"
	"unsafe"
)

type memoryStatusEx struct {
	dwLength                uint32
	dwMemoryLoad            uint32
	ullTotalPhys            uint64
	ullAvailPhys            uint64
	ullTotalPageFile        uint64
	ullAvailPageFile        uint64
	ullTotalVirtual         uint64
	ullAvailVirtual         uint64
	ullAvailExtendedVirtual uint64
}

var procGlobalMemoryStatusEx = syscall.NewLazyDLL("kernel32.dll").NewProc("GlobalMemoryStatusEx")

func detectTotalSystemRAMMB() int {
	var mem memoryStatusEx
	mem.dwLength = uint32(unsafe.Sizeof(mem))
	ret, _, _ := procGlobalMemoryStatusEx.Call(uintptr(unsafe.Pointer(&mem)))
	if ret == 0 || mem.ullTotalPhys == 0 {
		return 0
	}
	return int(mem.ullTotalPhys / (1024 * 1024))
}

func detectOSLocalHardware() LocalHardware {
	hw := LocalHardware{
		TotalRAMMB: detectTotalSystemRAMMB(),
		CPUThreads: runtime.NumCPU(),
	}

	ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
	defer cancel()
	cmd := exec.CommandContext(ctx, "nvidia-smi",
		"--query-gpu=name,memory.total",
		"--format=csv,noheader,nounits")
	cmd.SysProcAttr = &syscall.SysProcAttr{
		HideWindow:    true,
		CreationFlags: 0x08000000, // CREATE_NO_WINDOW
	}
	if out, err := cmd.Output(); err == nil {
		hw.GPUName, hw.VRAMTotalMB = parseNvidiaSMICSV(out)
	}
	return hw
}
