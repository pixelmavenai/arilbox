package hostinfo

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/pixelmavenai/arilbox/internal/execx"
)

// GPU is one NVIDIA GPU as reported by nvidia-smi (SPEC §7.2).
type GPU struct {
	Index              int
	Name               string
	UUID               string
	MemoryTotalBytes   uint64
	MemoryUsedBytes    uint64
	UtilizationPercent int
	DriverVersion      string
}

// gpuFields is the nvidia-smi --query-gpu list; parseGPUs expects this order.
const gpuFields = "index,name,uuid,memory.total,memory.used,utilization.gpu,driver_version"

// GPUQuery lists GPUs with nvidia-smi. A nil Runner, or one without
// nvidia-smi, means no GPUs.
type GPUQuery struct {
	Run execx.Runner
}

// GPUs returns the host's NVIDIA GPUs; none when nvidia-smi is not installed.
func (q GPUQuery) GPUs(ctx context.Context) ([]GPU, error) {
	if q.Run == nil {
		return []GPU{}, nil
	}
	out, err := q.Run.Run(ctx, execx.Spec{
		Program: execx.NvidiaSMI,
		Args:    []string{"--query-gpu=" + gpuFields, "--format=csv,noheader,nounits"},
		Timeout: 10 * time.Second,
	})
	if errors.Is(err, execx.ErrUnknownProgram) {
		return []GPU{}, nil
	}
	if err != nil {
		return nil, fmt.Errorf("query GPUs: %w", err)
	}
	return parseGPUs(string(out.Stdout))
}

// parseGPUs parses nvidia-smi CSV output (noheader, nounits). Memory is in
// MiB. Fields a GPU does not support read "[N/A]" and become zero.
func parseGPUs(text string) ([]GPU, error) {
	gpus := []GPU{}
	for line := range strings.Lines(text) {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		f := strings.Split(line, ",")
		if len(f) != 7 {
			return nil, fmt.Errorf("parse nvidia-smi line %q: %d fields, want 7", line, len(f))
		}
		for i := range f {
			f[i] = strings.TrimSpace(f[i])
		}
		idx, err := strconv.Atoi(f[0])
		if err != nil {
			return nil, fmt.Errorf("parse nvidia-smi index %q: %w", f[0], err)
		}
		gpus = append(gpus, GPU{
			Index:              idx,
			Name:               f[1],
			UUID:               f[2],
			MemoryTotalBytes:   mib(f[3]),
			MemoryUsedBytes:    mib(f[4]),
			UtilizationPercent: optInt(f[5]),
			DriverVersion:      f[6],
		})
	}
	return gpus, nil
}

func optInt(s string) int {
	n, err := strconv.Atoi(s)
	if err != nil {
		return 0
	}
	return n
}

func mib(s string) uint64 {
	n, err := strconv.ParseUint(s, 10, 64)
	if err != nil {
		return 0
	}
	return n << 20
}
