//go:build !windows

package tts

import (
	"context"
	"os"
	"os/exec"
	"runtime"
	"strconv"
	"strings"
	"time"
)

func detectTotalSystemRAMMB() int {
	data, err := os.ReadFile("/proc/meminfo")
	if err != nil {
		return 0
	}
	for line := range strings.SplitSeq(string(data), "\n") {
		if !strings.HasPrefix(line, "MemTotal:") {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) < 2 {
			continue
		}
		kb, err := strconv.Atoi(fields[1])
		if err != nil || kb <= 0 {
			return 0
		}
		return kb / 1024
	}
	return 0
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
	if out, err := cmd.Output(); err == nil {
		hw.GPUName, hw.VRAMTotalMB = parseNvidiaSMICSV(out)
	}
	return hw
}
