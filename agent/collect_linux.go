//go:build linux

package main

import (
	"errors"
	"fmt"
	"math"
	"os"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"
)

type cpuSample struct {
	total uint64
	idle  uint64
}

// Collector keeps tiny amount of deltas in memory between reports. Nothing
// runs between reports except the sleep timer, and files are only read at
// collection time.
type Collector struct {
	cores       int
	pageSize    int64
	prevCPU     cpuSample
	prevProc    map[int]uint64
	hasBaseline bool
}

func newCollector() (*Collector, error) {
	if _, err := os.Stat("/proc/stat"); err != nil {
		return nil, fmt.Errorf("read /proc/stat: %w", err)
	}
	cores := runtime.NumCPU()
	if cores < 1 {
		cores = 1
	}
	return &Collector{
		cores:    cores,
		pageSize: int64(os.Getpagesize()),
		prevProc: map[int]uint64{},
	}, nil
}

func (c *Collector) Collect() (Metrics, error) {
	nowCPU, err := readCPUTimes()
	if err != nil {
		return Metrics{}, err
	}
	if !c.hasBaseline {
		// First run: take a 100 ms baseline so CPU numbers are real even for
		// a one-shot report. The long-lived agent only takes this hit once.
		baseCPU := nowCPU
		baseProc := snapshotProcTicks()
		time.Sleep(100 * time.Millisecond)
		nowCPU, err = readCPUTimes()
		if err != nil {
			return Metrics{}, err
		}
		c.prevCPU = baseCPU
		c.prevProc = baseProc
		c.hasBaseline = true
	}

	var deltaTotal, deltaIdle uint64
	if nowCPU.total >= c.prevCPU.total {
		deltaTotal = nowCPU.total - c.prevCPU.total
	}
	if nowCPU.idle >= c.prevCPU.idle {
		deltaIdle = nowCPU.idle - c.prevCPU.idle
	}
	c.prevCPU = nowCPU

	cpuPct := 0.0
	if deltaTotal > 0 && deltaIdle <= deltaTotal {
		cpuPct = float64(deltaTotal-deltaIdle) / float64(deltaTotal) * 100
	}

	memTotal, memAvail, err := readMeminfo()
	if err != nil {
		return Metrics{}, err
	}
	memUsed := uint64(0)
	memPct := 0.0
	if memTotal > 0 {
		if memAvail > memTotal {
			memAvail = memTotal
		}
		memUsed = memTotal - memAvail
		memPct = float64(memUsed) / float64(memTotal) * 100
	}

	diskTotal, diskUsed, diskAvail, err := readDisk("/")
	if err != nil {
		return Metrics{}, err
	}
	diskPct := 0.0
	if denom := diskUsed + diskAvail; denom > 0 {
		diskPct = float64(diskUsed) / float64(denom) * 100
	}

	load1, err := readLoad1()
	if err != nil {
		return Metrics{}, err
	}
	uptime, err := readUptime()
	if err != nil {
		return Metrics{}, err
	}

	topCPU, topMem, current := collectProcesses(c.prevProc, deltaTotal, c.cores, c.pageSize)
	c.prevProc = current

	return Metrics{
		CPU:       round2(cpuPct),
		Mem:       round2(clampPct(memPct)),
		Disk:      round2(clampPct(diskPct)),
		MemUsed:   int64(memUsed),
		MemTotal:  int64(memTotal),
		DiskUsed:  int64(diskUsed),
		DiskTotal: int64(diskTotal),
		Load1:     round2(load1),
		Uptime:    uptime,
		Cores:     c.cores,
		TopCPU:    topCPU,
		TopMem:    topMem,
	}, nil
}

func readCPUTimes() (cpuSample, error) {
	data, err := os.ReadFile("/proc/stat")
	if err != nil {
		return cpuSample{}, err
	}
	return parseCPUStat(data)
}

func parseCPUStat(data []byte) (cpuSample, error) {
	for _, line := range strings.Split(string(data), "\n") {
		if !strings.HasPrefix(line, "cpu ") {
			continue
		}
		f := strings.Fields(line)
		// cpu user nice system idle iowait irq softirq steal [guest guest_nice]
		if len(f) < 9 {
			return cpuSample{}, errors.New("unexpected /proc/stat format")
		}
		var vals [8]uint64
		for i := 0; i < 8; i++ {
			v, err := strconv.ParseUint(f[i+1], 10, 64)
			if err != nil {
				return cpuSample{}, fmt.Errorf("parse /proc/stat: %w", err)
			}
			vals[i] = v
		}
		var s cpuSample
		for _, v := range vals {
			s.total += v
		}
		s.idle = vals[3] + vals[4] // idle + iowait
		return s, nil
	}
	return cpuSample{}, errors.New("no cpu line in /proc/stat")
}

func readMeminfo() (total, available uint64, err error) {
	data, err := os.ReadFile("/proc/meminfo")
	if err != nil {
		return 0, 0, err
	}
	return parseMeminfo(data)
}

func parseMeminfo(data []byte) (total, available uint64, err error) {
	vals := map[string]uint64{}
	for _, line := range strings.Split(string(data), "\n") {
		key, rest, ok := strings.Cut(line, ":")
		if !ok {
			continue
		}
		fields := strings.Fields(rest)
		if len(fields) == 0 {
			continue
		}
		v, perr := strconv.ParseUint(fields[0], 10, 64)
		if perr != nil {
			continue
		}
		vals[key] = v * 1024 // values are in kB
	}
	total, ok := vals["MemTotal"]
	if !ok || total == 0 {
		return 0, 0, errors.New("MemTotal missing from /proc/meminfo")
	}
	if avail, ok := vals["MemAvailable"]; ok {
		return total, min(avail, total), nil
	}
	// Older kernels: MemFree + Buffers + Cached + SReclaimable - Shmem.
	avail := vals["MemFree"] + vals["Buffers"] + vals["Cached"] + vals["SReclaimable"]
	if shmem := vals["Shmem"]; shmem < avail {
		avail -= shmem
	} else {
		avail = 0
	}
	return total, min(avail, total), nil
}

func readDisk(path string) (total, used, avail uint64, err error) {
	var st syscall.Statfs_t
	if err := syscall.Statfs(path, &st); err != nil {
		return 0, 0, 0, err
	}
	bsize := uint64(st.Bsize)
	total = st.Blocks * bsize
	used = (st.Blocks - st.Bfree) * bsize
	avail = st.Bavail * bsize
	return total, used, avail, nil
}

func readLoad1() (float64, error) {
	data, err := os.ReadFile("/proc/loadavg")
	if err != nil {
		return 0, err
	}
	return parseLoadavg(data)
}

func parseLoadavg(data []byte) (float64, error) {
	fields := strings.Fields(string(data))
	if len(fields) == 0 {
		return 0, errors.New("empty /proc/loadavg")
	}
	v, err := strconv.ParseFloat(fields[0], 64)
	if err != nil {
		return 0, fmt.Errorf("parse /proc/loadavg: %w", err)
	}
	return v, nil
}

func readUptime() (int64, error) {
	data, err := os.ReadFile("/proc/uptime")
	if err != nil {
		return 0, err
	}
	fields := strings.Fields(string(data))
	if len(fields) == 0 {
		return 0, errors.New("empty /proc/uptime")
	}
	v, err := strconv.ParseFloat(fields[0], 64)
	if err != nil || v < 0 {
		return 0, errors.New("parse /proc/uptime: invalid value")
	}
	return int64(v), nil
}

// parseProcStatLine extracts comm, utime+stime ticks and RSS pages from
// /proc/<pid>/stat. The comm field can contain spaces and parentheses, so the
// line is split at the last ')'.
func parseProcStatLine(line string) (name string, ticks uint64, rssPages int64, ok bool) {
	open := strings.IndexByte(line, '(')
	closeIdx := strings.LastIndexByte(line, ')')
	if open < 0 || closeIdx <= open {
		return "", 0, 0, false
	}
	name = line[open+1 : closeIdx]
	rest := strings.Fields(line[closeIdx+1:])
	// rest[0] is field 3 (state). utime is field 14 (index 11), stime is
	// field 15 (index 12), rss is field 24 (index 21).
	if len(rest) < 22 {
		return "", 0, 0, false
	}
	utime, err1 := strconv.ParseUint(rest[11], 10, 64)
	stime, err2 := strconv.ParseUint(rest[12], 10, 64)
	rss, err3 := strconv.ParseInt(rest[21], 10, 64)
	if err1 != nil || err2 != nil || err3 != nil {
		return "", 0, 0, false
	}
	return name, utime + stime, rss, true
}

func snapshotProcTicks() map[int]uint64 {
	out := map[int]uint64{}
	entries, err := os.ReadDir("/proc")
	if err != nil {
		return out
	}
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		pid, err := strconv.Atoi(e.Name())
		if err != nil || pid <= 0 {
			continue
		}
		data, err := os.ReadFile("/proc/" + e.Name() + "/stat")
		if err != nil {
			continue
		}
		_, ticks, _, ok := parseProcStatLine(string(data))
		if ok {
			out[pid] = ticks
		}
	}
	return out
}

func collectProcesses(prev map[int]uint64, deltaTotal uint64, cores int, pageSize int64) (topCPU, topMem []Process, current map[int]uint64) {
	current = map[int]uint64{}
	entries, err := os.ReadDir("/proc")
	if err != nil {
		return []Process{}, []Process{}, current
	}
	all := make([]Process, 0, 128)
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		pid, err := strconv.Atoi(e.Name())
		if err != nil || pid <= 0 {
			continue
		}
		data, err := os.ReadFile("/proc/" + e.Name() + "/stat")
		if err != nil {
			continue
		}
		name, ticks, rssPages, ok := parseProcStatLine(string(data))
		if !ok {
			continue
		}
		current[pid] = ticks
		delta := ticks
		if before, seen := prev[pid]; seen && ticks >= before {
			delta = ticks - before
		}
		var cpu float64
		if deltaTotal > 0 && delta > 0 {
			cpu = float64(delta) / float64(deltaTotal) * 100 * float64(cores)
			if maxCPU := float64(cores) * 100; cpu > maxCPU {
				cpu = maxCPU
			}
		}
		var mem int64
		if rssPages > 0 {
			mem = rssPages * pageSize
		}
		all = append(all, Process{Name: name, PID: pid, CPU: math.Round(cpu*100) / 100, Mem: mem})
	}

	byCPU := append([]Process(nil), all...)
	sort.Slice(byCPU, func(i, j int) bool {
		if byCPU[i].CPU != byCPU[j].CPU {
			return byCPU[i].CPU > byCPU[j].CPU
		}
		if byCPU[i].Mem != byCPU[j].Mem {
			return byCPU[i].Mem > byCPU[j].Mem
		}
		return byCPU[i].PID < byCPU[j].PID
	})
	if len(byCPU) > 5 {
		byCPU = byCPU[:5]
	}

	byMem := append([]Process(nil), all...)
	sort.Slice(byMem, func(i, j int) bool {
		if byMem[i].Mem != byMem[j].Mem {
			return byMem[i].Mem > byMem[j].Mem
		}
		if byMem[i].CPU != byMem[j].CPU {
			return byMem[i].CPU > byMem[j].CPU
		}
		return byMem[i].PID < byMem[j].PID
	})
	if len(byMem) > 5 {
		byMem = byMem[:5]
	}
	if byCPU == nil {
		byCPU = []Process{}
	}
	if byMem == nil {
		byMem = []Process{}
	}
	return byCPU, byMem, current
}

func round2(v float64) float64 { return math.Round(v*100) / 100 }

func clampPct(v float64) float64 {
	if v < 0 {
		return 0
	}
	if v > 100 {
		return 100
	}
	return v
}
