package main

// CPU sampling for one named process, using the same technique
// ~/tools/_builds/mactop uses (internal/app/processes.go): cgo bindings
// straight to libproc/Mach, not exec-ing `ps`/`top`/`powermetrics` — no
// subprocess at all. sysctl(CTL_KERN, KERN_PROC, KERN_PROC_ALL) enumerates
// every process's kinfo_proc (giving pid + a 16-byte-truncated comm name)
// to find a PID by name; proc_pidinfo(pid, PROC_PIDTASKINFO, ...) returns
// cumulative user+system CPU time in Mach absolute-time units, converted to
// nanoseconds via mach_timebase_info's numer/denom. CPU% is that cumulative
// time's delta since the previous sample, divided by the wall-clock delta —
// exactly what ps/top compute internally.

/*
#include <libproc.h>
#include <mach/mach_time.h>
#include <sys/sysctl.h>

static inline int proc_task_cpu_time(int pid, uint64_t *user, uint64_t *sys) {
    struct proc_taskinfo info;
    int ret = proc_pidinfo(pid, PROC_PIDTASKINFO, 0, &info, sizeof(info));
    if (ret != (int)sizeof(info)) {
        return -1;
    }
    *user = info.pti_total_user;
    *sys = info.pti_total_system;
    return 0;
}
*/
import "C"

import (
	"fmt"
	"sync"
	"time"
	"unsafe"
)

// findPID returns the PID of the (first, by kinfo_proc enumeration order)
// process whose comm name equals name (case-sensitive, matching ps's own
// COMMAND column truncation — up to 15 visible chars from a 16-byte
// buffer), and whose full executable path (via proc_pidpath, only checked
// when pathContains is non-empty) contains pathContains. This is how a
// same-named-but-unrelated binary (unlikely here, but cheap to guard) is
// told apart from KopiaBrowser's own Provider.appex.
func findPID(name string, pathContains string) (int, error) {
	mib := [3]C.int{C.CTL_KERN, C.KERN_PROC, C.KERN_PROC_ALL}

	var size C.size_t
	if rc, err := C.sysctl((*C.int)(unsafe.Pointer(&mib[0])), 3, nil, &size, nil, 0); rc != 0 {
		return 0, fmt.Errorf("sysctl size query: %w", err)
	}

	buf := make([]byte, size)
	if rc, err := C.sysctl((*C.int)(unsafe.Pointer(&mib[0])), 3, unsafe.Pointer(&buf[0]), &size, nil, 0); rc != 0 {
		return 0, fmt.Errorf("sysctl fetch: %w", err)
	}

	const kinfoSize = C.sizeof_struct_kinfo_proc

	count := int(size) / kinfoSize
	kprocs := (*[1 << 20]C.struct_kinfo_proc)(unsafe.Pointer(&buf[0]))[:count:count]

	for _, kp := range kprocs {
		pid := int(kp.kp_proc.p_pid)
		if pid == 0 {
			continue
		}

		comm := C.GoString(&kp.kp_proc.p_comm[0])
		if comm != name {
			continue
		}

		if pathContains == "" {
			return pid, nil
		}

		var pathBuf [C.PROC_PIDPATHINFO_MAXSIZE]C.char
		if n := C.proc_pidpath(C.int(pid), unsafe.Pointer(&pathBuf), C.PROC_PIDPATHINFO_MAXSIZE); n > 0 {
			if full := C.GoString(&pathBuf[0]); containsSubstring(full, pathContains) {
				return pid, nil
			}
		}
	}

	return 0, fmt.Errorf("no process named %q%s found", name, condPathSuffix(pathContains))
}

func condPathSuffix(pathContains string) string {
	if pathContains == "" {
		return ""
	}

	return fmt.Sprintf(" with path containing %q", pathContains)
}

func containsSubstring(s, substr string) bool {
	return len(substr) == 0 || (len(s) >= len(substr) && indexOf(s, substr) >= 0)
}

func indexOf(s, substr string) int {
	for i := 0; i+len(substr) <= len(s); i++ {
		if s[i:i+len(substr)] == substr {
			return i
		}
	}

	return -1
}

// CPUSampler tracks cumulative CPU time per PID across calls so CPUPercent
// can report a delta-over-wall-clock percentage — a single proc_pidinfo
// call only ever returns a cumulative total, never an instantaneous rate.
type CPUSampler struct {
	numer, denom uint64

	mu   sync.Mutex
	prev map[int]cpuSample
}

type cpuSample struct {
	totalNs uint64
	at      time.Time
}

func NewCPUSampler() *CPUSampler {
	var tb C.mach_timebase_info_data_t

	C.mach_timebase_info(&tb)

	denom := uint64(tb.denom)
	if denom == 0 {
		denom = 1
	}

	return &CPUSampler{numer: uint64(tb.numer), denom: denom, prev: map[int]cpuSample{}}
}

// CPUPercent returns pid's CPU usage (0-100, can exceed 100 on a
// multi-threaded process using more than one core, same as ps/top) since
// the previous call for that pid. The first call for a given pid always
// returns 0 — there is no previous sample to diff against yet.
func (c *CPUSampler) CPUPercent(pid int) (float64, error) {
	var userTicks, sysTicks C.uint64_t

	if C.proc_task_cpu_time(C.int(pid), &userTicks, &sysTicks) != 0 {
		c.mu.Lock()
		delete(c.prev, pid) // pid is gone or inaccessible; don't diff a stale sample against its replacement
		c.mu.Unlock()

		return 0, fmt.Errorf("proc_pidinfo(%d, PROC_PIDTASKINFO): unavailable (process gone or not permitted)", pid)
	}

	totalTicks := uint64(userTicks) + uint64(sysTicks)
	totalNs := totalTicks * c.numer / c.denom
	now := time.Now()

	c.mu.Lock()
	defer c.mu.Unlock()

	var pct float64

	if prev, ok := c.prev[pid]; ok {
		wallDelta := now.Sub(prev.at)
		if wallDelta > 0 && totalNs >= prev.totalNs {
			pct = float64(totalNs-prev.totalNs) / float64(wallDelta.Nanoseconds()) * 100.0
		}
	}

	c.prev[pid] = cpuSample{totalNs: totalNs, at: now}

	return pct, nil
}
