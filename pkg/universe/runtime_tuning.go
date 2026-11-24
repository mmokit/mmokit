package universe

import (
	"math"
	"os"
	"runtime"
	"runtime/debug"
	"runtime/metrics"
	"strconv"
	"strings"
	"sync"
)

// cgroupMemoryMax is the cgroup v2 file holding the container's memory limit:
// a byte count, or "max" when unlimited.
const cgroupMemoryMax = "/sys/fs/cgroup/memory.max"

// runtimeTuningOnce applies the process-wide runtime defaults once per OS
// process: the memory limit is a runtime setting, not a per-Process one, and a
// test binary or an all-in-one process may start several Processes.
var runtimeTuningOnce sync.Once

// applyDefaultMemoryLimit sets the Go soft memory limit (GOMEMLIMIT) to 80% of
// the cgroup v2 memory limit at cgroupPath, so the collector works harder as
// the container approaches its limit instead of being OOM-killed (endstate
// §4.7). It does nothing when GOMEMLIMIT is set in the environment (the
// runtime has already applied it and it wins), or when the cgroup file is
// missing or reads "max". It returns the limit it set and whether it set one.
func applyDefaultMemoryLimit(getenv func(string) string, cgroupPath string) (int64, bool) {
	if getenv("GOMEMLIMIT") != "" {
		return 0, false
	}
	raw, err := os.ReadFile(cgroupPath)
	if err != nil {
		return 0, false
	}
	n, err := strconv.ParseInt(strings.TrimSpace(string(raw)), 10, 64)
	if err != nil || n <= 0 {
		return 0, false
	}
	// 80% in integers, without overflowing near MaxInt64.
	limit := n/10*8 + n%10*8/10
	debug.SetMemoryLimit(limit)
	return limit, true
}

// applyRuntimeTuning applies applyDefaultMemoryLimit once per OS process and
// logs the effective GOMEMLIMIT, GOGC and GOMAXPROCS, read back from the
// runtime so the line reports what is in force, whatever set it.
func (c *Process) applyRuntimeTuning() {
	runtimeTuningOnce.Do(func() {
		_, fromCgroup := applyDefaultMemoryLimit(os.Getenv, cgroupMemoryMax)

		samples := []metrics.Sample{{Name: "/gc/gomemlimit:bytes"}, {Name: "/gc/gogc:percent"}}
		metrics.Read(samples)
		memLimit := "unlimited"
		if v := samples[0].Value.Uint64(); v < math.MaxInt64 {
			memLimit = strconv.FormatUint(v, 10) + " bytes"
		}
		source := "runtime default"
		switch {
		case os.Getenv("GOMEMLIMIT") != "":
			source = "GOMEMLIMIT"
		case fromCgroup:
			source = "80% of " + cgroupMemoryMax
		}
		gogc := "off"
		if v := samples[1].Value.Uint64(); v != 0 {
			gogc = strconv.FormatUint(v, 10)
		}
		c.Log.Log(CatMeshCell, "runtime: GOMEMLIMIT=%s (%s) GOGC=%s GOMAXPROCS=%d",
			memLimit, source, gogc, runtime.GOMAXPROCS(0))
	})
}
