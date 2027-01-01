//go:build linux

package main

import (
	"bytes"
	"errors"
	"math"
	"os"
	"runtime"
	"strconv"
	"syscall"
	"time"
	"unsafe"
)

type cpuSample struct {
	total uint64
	idle  uint64
}

// procCandidate is a process entry kept while scanning /proc. Names live in a
// shared arena so only the top 5 processes allocate name strings.
type procCandidate struct {
	nameOff uint32
	nameLen uint32
	pid     int
	cpu     float64
	mem     int64
}

// Collector keeps tiny amount of deltas in memory between reports. Nothing
// runs between reports except the sleep timer, and files are only read at
// collection time.
//
// Scratch buffers below are reused across collections to avoid allocating per
// process. Nothing in them aliases the returned Metrics: process names are
// copied into fresh strings and the top lists are fresh slices.
type Collector struct {
	cores       int
	pageSize    int64
	procPath    string
	prevCPU     cpuSample
	prevProc    map[int]uint64
	curProc     map[int]uint64
	hasBaseline bool

	buf        []byte
	dirBuf     []byte
	pathBuf    [40]byte
	pids       []int
	names      []byte
	candidates []procCandidate
}

func newCollector() (*Collector, error) {
	cores := runtime.NumCPU()
	if cores < 1 {
		cores = 1
	}
	return &Collector{
		cores:    cores,
		pageSize: int64(os.Getpagesize()),
		procPath: "/proc",
		prevProc: map[int]uint64{},
		curProc:  map[int]uint64{},
	}, nil
}

func (c *Collector) ensureBuffers() {
	if c.procPath == "" {
		c.procPath = "/proc"
	}
	if c.cores < 1 {
		c.cores = runtime.NumCPU()
		if c.cores < 1 {
			c.cores = 1
		}
	}
	if c.pageSize <= 0 {
		c.pageSize = int64(os.Getpagesize())
	}
	if cap(c.buf) == 0 {
		c.buf = make([]byte, 0, 4096)
	}
	if len(c.dirBuf) == 0 {
		c.dirBuf = make([]byte, 32*1024)
	}
	if c.pids == nil {
		c.pids = make([]int, 0, 256)
	}
	if c.names == nil {
		c.names = make([]byte, 0, 4096)
	}
	if c.candidates == nil {
		c.candidates = make([]procCandidate, 0, 256)
	}
	if c.prevProc == nil {
		c.prevProc = make(map[int]uint64)
	}
	if c.curProc == nil {
		c.curProc = make(map[int]uint64)
	}
}

// Collect reads every available metric. Sources that are unreadable on a
// restricted system (for example /proc/stat, /proc/loadavg or /proc/uptime on
// Android/Termux, or a hardened /proc mount) simply report zero instead of
// failing the whole report, so memory, disk and readable process data still
// reach the hub.
func (c *Collector) Collect() (Metrics, error) {
	c.ensureBuffers()
	// A directory fd lets every read below use openat relative to procPath,
	// skipping two path components per process. If procPath cannot be opened
	// as a directory (restricted proc mounts), fall back to absolute reads.
	dirfd, err := syscall.Open(c.procPath, syscall.O_RDONLY|syscall.O_DIRECTORY|syscall.O_CLOEXEC, 0)
	if err != nil {
		dirfd = -1
	}
	if dirfd >= 0 {
		defer syscall.Close(dirfd)
	}

	var deltaTotal uint64
	cpuPct := 0.0
	nowCPU, cpuErr := c.readCPUTimes(dirfd)
	if cpuErr == nil && !c.hasBaseline {
		// First run: take a 100 ms baseline so CPU numbers are real even for
		// a one-shot report. The long-lived agent only takes this hit once.
		baseCPU := nowCPU
		clear(c.prevProc)
		c.snapshotProcTicks(dirfd, c.prevProc)
		time.Sleep(100 * time.Millisecond)
		if next, err := c.readCPUTimes(dirfd); err == nil {
			nowCPU = next
			if dirfd >= 0 {
				// snapshotProcTicks and collectProcesses both enumerate the
				// directory; rewind between the two getdents passes.
				_, _ = syscall.Seek(dirfd, 0, 0)
			}
			c.prevCPU = baseCPU
			c.hasBaseline = true
		} else {
			cpuErr = err
		}
	}
	if cpuErr == nil {
		var deltaIdle uint64
		if nowCPU.total >= c.prevCPU.total {
			deltaTotal = nowCPU.total - c.prevCPU.total
		}
		if nowCPU.idle >= c.prevCPU.idle {
			deltaIdle = nowCPU.idle - c.prevCPU.idle
		}
		if deltaTotal > 0 && deltaIdle <= deltaTotal {
			cpuPct = float64(deltaTotal-deltaIdle) / float64(deltaTotal) * 100
		}
		c.prevCPU = nowCPU
	}

	memUsed := uint64(0)
	memPct := 0.0
	memTotal, memAvail, memErr := c.readMeminfo(dirfd)
	if memErr == nil && memTotal > 0 {
		if memAvail > memTotal {
			memAvail = memTotal
		}
		memUsed = memTotal - memAvail
		memPct = float64(memUsed) / float64(memTotal) * 100
	}

	diskPct := 0.0
	diskTotal, diskUsed, diskAvail, diskErr := readDisk("/")
	if diskErr == nil {
		if denom := diskUsed + diskAvail; denom > 0 {
			diskPct = float64(diskUsed) / float64(denom) * 100
		}
	}

	load1, loadErr := c.readLoad1(dirfd)
	if loadErr != nil {
		load1 = 0
	}
	uptime, uptimeErr := c.readUptime(dirfd)
	if uptimeErr != nil {
		uptime = 0
	}

	topCPU, topMem := c.collectProcesses(dirfd, deltaTotal)

	return Metrics{
		CPU:       round2(clampPct(cpuPct)),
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

// NUL-terminated relative paths for openat on the /proc directory fd.
var (
	procStatPath    = [5]byte{'s', 't', 'a', 't', 0}
	procMeminfoPath = [8]byte{'m', 'e', 'm', 'i', 'n', 'f', 'o', 0}
	procLoadavgPath = [8]byte{'l', 'o', 'a', 'd', 'a', 'v', 'g', 0}
	procUptimePath  = [7]byte{'u', 'p', 't', 'i', 'm', 'e', 0}
)

// openatPath opens a NUL-terminated path relative to dirfd with a raw openat
// syscall so neither the path nor the returned descriptor allocate.
func openatPath(dirfd int, path []byte) (int, error) {
	for {
		r0, _, errno := syscall.RawSyscall6(syscall.SYS_OPENAT,
			uintptr(dirfd), uintptr(unsafe.Pointer(&path[0])),
			uintptr(syscall.O_RDONLY|syscall.O_CLOEXEC), 0, 0, 0)
		if errno == syscall.EINTR {
			continue
		}
		if errno != 0 {
			return -1, errno
		}
		return int(r0), nil
	}
}

// maxProcFileBytes bounds how much a single proc file can make the collector
// allocate. Even /proc/stat on very large machines stays well under this.
const maxProcFileBytes = 8 << 20

// readAllFD reads a proc file into buf, growing it only if needed. The
// returned slice reuses buf's storage and is valid until the next read.
//
// procfs generates file contents on read and returns the whole file in one
// short read when it fits, so a read smaller than the destination buffer is
// the end of the file. Stopping there saves the extra read() that returned 0
// for every proc file on every collection (one per process for /proc/pid/stat).
func readAllFD(fd int, buf []byte) ([]byte, error) {
	buf = buf[:0]
	for {
		if len(buf) == cap(buf) {
			if cap(buf) >= maxProcFileBytes {
				return buf, errors.New("proc file too large")
			}
			newCap := cap(buf)*2 + 512
			if newCap > maxProcFileBytes {
				newCap = maxProcFileBytes
			}
			nb := make([]byte, len(buf), newCap)
			copy(nb, buf)
			buf = nb
		}
		dst := buf[len(buf):cap(buf)]
		r0, _, errno := syscall.RawSyscall(syscall.SYS_READ,
			uintptr(fd), uintptr(unsafe.Pointer(&dst[0])), uintptr(len(dst)))
		n := int(r0)
		if n > 0 {
			buf = buf[:len(buf)+n]
		}
		if errno != 0 {
			if errno == syscall.EINTR {
				continue
			}
			return buf, errno
		}
		if n < len(dst) {
			return buf, nil
		}
	}
}

// readProcFile reads a small file from the proc directory into the shared
// scratch buffer. The returned bytes are valid until the next read.
func closeFD(fd int) {
	_, _, _ = syscall.RawSyscall(syscall.SYS_CLOSE, uintptr(fd), 0, 0)
}

func (c *Collector) readProcFile(dirfd int, path []byte, name string) ([]byte, error) {
	fd := -1
	var err error
	if dirfd >= 0 {
		fd, err = openatPath(dirfd, path)
	} else {
		// Fallback for a proc directory that could not be opened as a
		// directory: read the file by absolute path.
		full := c.procPath + "/" + name
		for {
			fd, err = syscall.Open(full, syscall.O_RDONLY|syscall.O_CLOEXEC, 0)
			if err != syscall.EINTR {
				break
			}
		}
	}
	if err != nil {
		return nil, &os.PathError{Op: "open", Path: c.procPath + "/" + name, Err: err}
	}
	data, rerr := readAllFD(fd, c.buf)
	closeFD(fd)
	c.buf = data[:0]
	if rerr != nil {
		return nil, &os.PathError{Op: "read", Path: c.procPath + "/" + name, Err: rerr}
	}
	return data, nil
}

func (c *Collector) readCPUTimes(dirfd int) (cpuSample, error) {
	data, err := c.readProcFile(dirfd, procStatPath[:], "stat")
	if err != nil {
		return cpuSample{}, err
	}
	return parseCPUStat(data)
}

func isSpaceByte(c byte) bool {
	return c == ' ' || c == '\t' || c == '\n' || c == '\v' || c == '\f' || c == '\r'
}

func parseUintBytes(b []byte) (uint64, bool) {
	if len(b) == 0 {
		return 0, false
	}
	var v uint64
	for _, ch := range b {
		if ch < '0' || ch > '9' {
			return 0, false
		}
		d := uint64(ch - '0')
		if v > (math.MaxUint64-d)/10 {
			return 0, false
		}
		v = v*10 + d
	}
	return v, true
}

func parseIntBytes(b []byte) (int64, bool) {
	if len(b) == 0 {
		return 0, false
	}
	neg := false
	switch b[0] {
	case '-':
		neg = true
		b = b[1:]
	case '+':
		b = b[1:]
	}
	if len(b) == 0 {
		return 0, false
	}
	var v uint64
	for _, ch := range b {
		if ch < '0' || ch > '9' {
			return 0, false
		}
		d := uint64(ch - '0')
		if v > (math.MaxUint64-d)/10 {
			return 0, false
		}
		v = v*10 + d
	}
	if neg {
		if v > 1<<63 {
			return 0, false
		}
		return -int64(v), true
	}
	if v > math.MaxInt64 {
		return 0, false
	}
	return int64(v), true
}

func parseCPUStat(data []byte) (cpuSample, error) {
	for len(data) > 0 {
		line := data
		if i := bytes.IndexByte(data, '\n'); i >= 0 {
			line = data[:i]
			data = data[i+1:]
		} else {
			data = nil
		}
		if len(line) < 4 || line[0] != 'c' || line[1] != 'p' || line[2] != 'u' || line[3] != ' ' {
			continue
		}
		rest := line[4:]
		// cpu user nice system idle iowait irq softirq steal [guest guest_nice]
		var vals [8]uint64
		for i := range vals {
			for len(rest) > 0 && isSpaceByte(rest[0]) {
				rest = rest[1:]
			}
			j := 0
			for j < len(rest) && !isSpaceByte(rest[j]) {
				j++
			}
			if j == 0 {
				return cpuSample{}, errors.New("unexpected /proc/stat format")
			}
			v, ok := parseUintBytes(rest[:j])
			if !ok {
				return cpuSample{}, errors.New("parse /proc/stat: invalid syntax")
			}
			vals[i] = v
			rest = rest[j:]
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

func (c *Collector) readMeminfo(dirfd int) (total, available uint64, err error) {
	data, err := c.readProcFile(dirfd, procMeminfoPath[:], "meminfo")
	if err != nil {
		return 0, 0, err
	}
	return parseMeminfo(data)
}

func parseMeminfo(data []byte) (total, available uint64, err error) {
	var (
		memTotal, memAvail                     uint64
		memFree, buffers, cached, sReclaimable uint64
		shmem                                  uint64
		hasTotal, hasAvail                     bool
	)
	for len(data) > 0 {
		line := data
		if i := bytes.IndexByte(data, '\n'); i >= 0 {
			line = data[:i]
			data = data[i+1:]
		} else {
			data = nil
		}
		colon := bytes.IndexByte(line, ':')
		if colon <= 0 {
			continue
		}
		rest := line[colon+1:]
		for len(rest) > 0 && isSpaceByte(rest[0]) {
			rest = rest[1:]
		}
		j := 0
		for j < len(rest) && !isSpaceByte(rest[j]) {
			j++
		}
		if j == 0 {
			continue
		}
		v, ok := parseUintBytes(rest[:j])
		if !ok {
			continue
		}
		// Ignore absurd values that would overflow when converted to bytes
		// (real machines are many orders of magnitude below 16 PiB).
		if v > (1<<54)/1024 {
			continue
		}
		v *= 1024 // values are in kB
		switch string(line[:colon]) {
		case "MemTotal":
			memTotal, hasTotal = v, true
		case "MemAvailable":
			memAvail, hasAvail = v, true
		case "MemFree":
			memFree = v
		case "Buffers":
			buffers = v
		case "Cached":
			cached = v
		case "SReclaimable":
			sReclaimable = v
		case "Shmem":
			shmem = v
		}
	}
	if !hasTotal || memTotal == 0 {
		return 0, 0, errors.New("MemTotal missing from /proc/meminfo")
	}
	if hasAvail {
		return memTotal, min(memAvail, memTotal), nil
	}
	// Older kernels: MemFree + Buffers + Cached + SReclaimable - Shmem.
	avail := memFree + buffers + cached + sReclaimable
	if shmem < avail {
		avail -= shmem
	} else {
		avail = 0
	}
	return memTotal, min(avail, memTotal), nil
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

func (c *Collector) readLoad1(dirfd int) (float64, error) {
	data, err := c.readProcFile(dirfd, procLoadavgPath[:], "loadavg")
	if err != nil {
		return 0, err
	}
	return parseLoadavg(data)
}

func parseLoadavg(data []byte) (float64, error) {
	i := 0
	for i < len(data) && isSpaceByte(data[i]) {
		i++
	}
	j := i
	for j < len(data) && !isSpaceByte(data[j]) {
		j++
	}
	if j == i {
		return 0, errors.New("empty /proc/loadavg")
	}
	v, err := strconv.ParseFloat(string(data[i:j]), 64)
	if err != nil || math.IsNaN(v) || math.IsInf(v, 0) {
		return 0, errors.New("parse /proc/loadavg: invalid value")
	}
	return v, nil
}

func (c *Collector) readUptime(dirfd int) (int64, error) {
	data, err := c.readProcFile(dirfd, procUptimePath[:], "uptime")
	if err != nil {
		return 0, err
	}
	return parseUptime(data)
}

func parseUptime(data []byte) (int64, error) {
	i := 0
	for i < len(data) && isSpaceByte(data[i]) {
		i++
	}
	j := i
	for j < len(data) && !isSpaceByte(data[j]) {
		j++
	}
	if j == i {
		return 0, errors.New("empty /proc/uptime")
	}
	v, err := strconv.ParseFloat(string(data[i:j]), 64)
	if err != nil || math.IsNaN(v) || math.IsInf(v, 0) || v < 0 || v >= float64(math.MaxInt64) {
		return 0, errors.New("parse /proc/uptime: invalid value")
	}
	return int64(v), nil
}

// parseProcStat extracts the comm bounds, utime+stime ticks and RSS pages from
// a /proc/<pid>/stat file. The comm field can contain spaces and parentheses,
// so the line is split at the last ')'. It performs no allocations.
func parseProcStat(data []byte) (nameStart, nameEnd int, ticks uint64, rssPages int64, ok bool) {
	open := bytes.IndexByte(data, '(')
	closeIdx := bytes.LastIndexByte(data, ')')
	if open < 0 || closeIdx <= open {
		return 0, 0, 0, 0, false
	}
	rest := data[closeIdx+1:]
	// field 0 is field 3 (state). utime is field 14 (index 11), stime is
	// field 15 (index 12), rss is field 24 (index 21).
	for field := 0; field <= 21; field++ {
		for len(rest) > 0 && isSpaceByte(rest[0]) {
			rest = rest[1:]
		}
		if len(rest) == 0 {
			return 0, 0, 0, 0, false
		}
		j := 0
		for j < len(rest) && !isSpaceByte(rest[j]) {
			j++
		}
		tok := rest[:j]
		switch field {
		case 11:
			v, okv := parseUintBytes(tok)
			if !okv {
				return 0, 0, 0, 0, false
			}
			ticks = v
		case 12:
			v, okv := parseUintBytes(tok)
			if !okv {
				return 0, 0, 0, 0, false
			}
			ticks += v
		case 21:
			v, okv := parseIntBytes(tok)
			if !okv {
				return 0, 0, 0, 0, false
			}
			rssPages = v
		}
		rest = rest[j:]
	}
	return open + 1, closeIdx, ticks, rssPages, true
}

// parseProcStatLine extracts comm, utime+stime ticks and RSS pages from
// /proc/<pid>/stat.
func parseProcStatLine(line string) (name string, ticks uint64, rssPages int64, ok bool) {
	ns, ne, ticks, rss, ok := parseProcStat([]byte(line))
	if !ok {
		return "", 0, 0, false
	}
	return line[ns:ne], ticks, rss, true
}

func parsePIDBytes(b []byte) (int, bool) {
	if len(b) == 0 {
		return 0, false
	}
	var v uint64
	for _, ch := range b {
		if ch < '0' || ch > '9' {
			return 0, false
		}
		d := uint64(ch - '0')
		if v > (math.MaxUint64-d)/10 {
			return 0, false
		}
		v = v*10 + d
	}
	if v == 0 || v > uint64(^uint(0)>>1) {
		return 0, false
	}
	return int(v), true
}

var direntNameOffset = func() int {
	var d syscall.Dirent
	return int(unsafe.Offsetof(d.Name))
}()

// listPIDs enumerates numeric entries in the open proc directory with raw
// getdents64 so no DirEntry slice or lstat per entry is needed.
func (c *Collector) listPIDs(dirfd int) []int {
	pids := c.pids[:0]
	buf := c.dirBuf
	for {
		n, _, errno := syscall.RawSyscall(syscall.SYS_GETDENTS64,
			uintptr(dirfd), uintptr(unsafe.Pointer(&buf[0])), uintptr(len(buf)))
		if errno != 0 {
			if errno == syscall.EINTR {
				continue
			}
			break
		}
		total := int(n)
		if total == 0 {
			break
		}
		for off := 0; off+direntNameOffset < total; {
			d := (*syscall.Dirent)(unsafe.Pointer(&buf[off]))
			reclen := int(d.Reclen)
			if reclen < direntNameOffset+1 || off+reclen > total {
				break
			}
			if d.Type == syscall.DT_DIR || d.Type == syscall.DT_UNKNOWN {
				name := buf[off+direntNameOffset : off+reclen]
				if i := bytes.IndexByte(name, 0); i >= 0 {
					name = name[:i]
				}
				if pid, ok := parsePIDBytes(name); ok {
					pids = append(pids, pid)
				}
			}
			off += reclen
		}
	}
	c.pids = pids
	return pids
}

// readPIDStat reads /proc/<pid>/stat via the proc directory fd into the shared
// scratch buffer. The returned bytes are valid until the next read.
func (c *Collector) readPIDStat(dirfd, pid int) ([]byte, error) {
	p := strconv.AppendInt(c.pathBuf[:0], int64(pid), 10)
	p = append(p, '/', 's', 't', 'a', 't', 0)
	fd, err := openatPath(dirfd, p)
	if err != nil {
		return nil, err
	}
	data, rerr := readAllFD(fd, c.buf)
	closeFD(fd)
	c.buf = data[:0]
	return data, rerr
}

func (c *Collector) snapshotProcTicks(dirfd int, out map[int]uint64) {
	if dirfd < 0 {
		return
	}
	pids := c.listPIDs(dirfd)
	for _, pid := range pids {
		data, err := c.readPIDStat(dirfd, pid)
		if err != nil {
			continue
		}
		_, _, ticks, _, ok := parseProcStat(data)
		if ok {
			out[pid] = ticks
		}
	}
}

func betterCPU(a, b procCandidate) bool {
	if a.cpu != b.cpu {
		return a.cpu > b.cpu
	}
	if a.mem != b.mem {
		return a.mem > b.mem
	}
	return a.pid < b.pid
}

func betterMem(a, b procCandidate) bool {
	if a.mem != b.mem {
		return a.mem > b.mem
	}
	if a.cpu != b.cpu {
		return a.cpu > b.cpu
	}
	return a.pid < b.pid
}

func topInsert(top *[5]procCandidate, n *int, cand procCandidate, better func(a, b procCandidate) bool) {
	k := *n
	if k == 5 {
		if !better(cand, top[4]) {
			return
		}
		i := 4
		for i > 0 && better(cand, top[i-1]) {
			top[i] = top[i-1]
			i--
		}
		top[i] = cand
		return
	}
	i := k
	for i > 0 && better(cand, top[i-1]) {
		top[i] = top[i-1]
		i--
	}
	top[i] = cand
	*n = k + 1
}

func (c *Collector) collectProcesses(dirfd int, deltaTotal uint64) (topCPU, topMem []Process) {
	clear(c.curProc)
	if dirfd < 0 {
		c.prevProc, c.curProc = c.curProc, c.prevProc
		return []Process{}, []Process{}
	}
	pids := c.listPIDs(dirfd)
	names := c.names[:0]
	cands := c.candidates[:0]
	coresF := float64(c.cores)
	maxCPU := coresF * 100
	deltaTotalF := float64(deltaTotal)

	for _, pid := range pids {
		data, err := c.readPIDStat(dirfd, pid)
		if err != nil {
			continue
		}
		nameStart, nameEnd, ticks, rssPages, ok := parseProcStat(data)
		if !ok {
			continue
		}
		c.curProc[pid] = ticks
		delta := ticks
		if before, seen := c.prevProc[pid]; seen && ticks >= before {
			delta = ticks - before
		}
		var cpu float64
		if deltaTotal > 0 && delta > 0 {
			cpu = float64(delta) / deltaTotalF * 100 * coresF
			if cpu > maxCPU {
				cpu = maxCPU
			}
		}
		var mem int64
		if rssPages > 0 {
			mem = rssPages * c.pageSize
		}
		off := uint32(len(names))
		names = append(names, data[nameStart:nameEnd]...)
		cands = append(cands, procCandidate{
			pid:     pid,
			nameOff: off,
			nameLen: uint32(nameEnd - nameStart),
			cpu:     math.Round(cpu*100) / 100,
			mem:     mem,
		})
	}
	c.names = names
	c.candidates = cands
	c.prevProc, c.curProc = c.curProc, c.prevProc
	return topProcesses(cands, names)
}

// topProcesses selects the top 5 processes by CPU and by memory with the same
// tie-breaking as a full sort, in O(n) time and without sorting two copies.
func topProcesses(cands []procCandidate, names []byte) (topCPU, topMem []Process) {
	var topC, topM [5]procCandidate
	nC, nM := 0, 0
	for _, cand := range cands {
		topInsert(&topC, &nC, cand, betterCPU)
		topInsert(&topM, &nM, cand, betterMem)
	}
	materialize := func(top *[5]procCandidate, n int, reuse []Process) []Process {
		out := make([]Process, n)
		for i := 0; i < n; i++ {
			cand := top[i]
			name := ""
			for j := range reuse {
				if reuse[j].PID == cand.pid {
					name = reuse[j].Name
					break
				}
			}
			if name == "" {
				name = string(names[cand.nameOff : cand.nameOff+cand.nameLen])
			}
			out[i] = Process{Name: name, PID: cand.pid, CPU: cand.cpu, Mem: cand.mem}
		}
		return out
	}
	topCPU = materialize(&topC, nC, nil)
	topMem = materialize(&topM, nM, topCPU)
	return topCPU, topMem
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
