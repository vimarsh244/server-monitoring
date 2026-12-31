//go:build linux

package main

import (
	"bytes"
	"fmt"
	"math"
	"math/rand"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"
)

// makeStatLine builds a realistic /proc/<pid>/stat line. utime is field 14
// (index 11 after the comm) and rss is field 24 (index 21).
func makeStatLine(pid int, comm string, utime, stime uint64, rss int64) string {
	return fmt.Sprintf("%d (%s) S 1 %d %d 0 -1 4194560 100 0 0 0 %d %d 0 0 20 0 1 0 999 123456 %d 0 0 0 0 0\n",
		pid, comm, pid, pid, utime, stime, rss)
}

// refParseProcStatLine is the original string-based parser, kept here as a
// differential oracle for parseProcStatLine.
func refParseProcStatLine(line string) (name string, ticks uint64, rssPages int64, ok bool) {
	open := strings.IndexByte(line, '(')
	closeIdx := strings.LastIndexByte(line, ')')
	if open < 0 || closeIdx <= open {
		return "", 0, 0, false
	}
	name = line[open+1 : closeIdx]
	rest := strings.Fields(line[closeIdx+1:])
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

// refCollectProcesses mirrors the original os.ReadDir/sort implementation.
func refCollectProcesses(dir string, prev map[int]uint64, deltaTotal uint64, cores int, pageSize int64) (topCPU, topMem []Process) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return []Process{}, []Process{}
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
		data, err := os.ReadFile(filepath.Join(dir, e.Name(), "stat"))
		if err != nil {
			continue
		}
		name, ticks, rssPages, ok := refParseProcStatLine(string(data))
		if !ok {
			continue
		}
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
	return byCPU, byMem
}

func TestParseProcStatDifferential(t *testing.T) {
	cases := []string{
		makeStatLine(1234, "my (weird) proc", 25, 15, 789),
		makeStatLine(1, "init", 0, 0, 0),
		makeStatLine(2, "a)b(c", 10, 20, 30),
		makeStatLine(3, "((", 1, 2, 3),
		makeStatLine(4, "))", 1, 2, 3),
		makeStatLine(5, "()", 1, 2, 3),
		makeStatLine(6, "name with\ttab", 7, 8, 9),
		makeStatLine(7, " science ", 18446744073709551615, 0, 1),
		makeStatLine(8, "overflow", 18446744073709551615, 1, 1),
		makeStatLine(9, "neg rss", 5, 6, -123),
		makeStatLine(10, "plus", 5, 6, 7),
		"garbage",
		"",
		"1 (x) S 1 2 3",
		"1 (x) S " + strings.Repeat("0 ", 20),
		strings.Replace(makeStatLine(11, "tabs", 3, 4, 5), " ", "\t", -1),
		strings.Replace(makeStatLine(12, "crlf", 3, 4, 5), "\n", "\r\n", 1),
		strings.Replace(makeStatLine(13, "plusfield", 3, 4, 5), " 3 4 ", " +3 4 ", 1),
		strings.Replace(makeStatLine(14, "badticks", 3, 4, 5), " 3 4 ", " x 4 ", 1),
		strings.Replace(makeStatLine(15, "badrss", 3, 4, 5), " 5 0 0 0 0 0", " x 0 0 0 0 0", 1),
	}
	for i, line := range cases {
		gotName, gotTicks, gotRSS, gotOK := parseProcStatLine(line)
		wantName, wantTicks, wantRSS, wantOK := refParseProcStatLine(line)
		if gotName != wantName || gotTicks != wantTicks || gotRSS != wantRSS || gotOK != wantOK {
			t.Errorf("case %d %q: got (%q,%d,%d,%v), want (%q,%d,%d,%v)",
				i, line, gotName, gotTicks, gotRSS, gotOK, wantName, wantTicks, wantRSS, wantOK)
		}
	}
}

func TestParseCPUStatEdgeCases(t *testing.T) {
	// Extra fields (guest/guest_nice) are ignored, as before.
	s, err := parseCPUStat([]byte("\ncpu  100 20 30 800 50 5 5 10 999 999\r\ncpu0 1 2 3 4\n"))
	if err != nil {
		t.Fatal(err)
	}
	if s.total != 1020 || s.idle != 850 {
		t.Fatalf("got %+v, want total=1020 idle=850", s)
	}
	for _, bad := range []string{
		"",
		"cpu0 1 2 3 4 5 6 7 8\n",
		"cpu 1 2 3 4 5 6 7\n",
		"cpu 1 2 3 4 5 6 7 x\n",
		"cpu 1 2 3 4 5 6 -7 8\n",
	} {
		if _, err := parseCPUStat([]byte(bad)); err == nil {
			t.Errorf("parseCPUStat(%q) expected error", bad)
		}
	}
}

func TestParseMeminfoEdgeCases(t *testing.T) {
	cases := []struct {
		in        string
		wantTotal uint64
		wantAvail uint64
		wantErr   bool
	}{
		{"MemTotal: 1000 kB\nMemAvailable: 400 kB\n", 1000 * 1024, 400 * 1024, false},
		{"MemTotal: 1000 kB\nMemAvailable: oops\nMemFree: 100 kB\nBuffers: 50 kB\nCached: 200 kB\nSReclaimable: 30 kB\nShmem: 10 kB\n", 1000 * 1024, 370 * 1024, false},
		{"MemTotal: 1000 kB\nMemAvailable: 0 kB\n", 1000 * 1024, 0, false},
		{"MemTotal: 1000 kB\nMemFree: 100 kB\nBuffers: 50 kB\nCached: 200 kB\nSReclaimable: 30 kB\nShmem: 9999 kB\n", 1000 * 1024, 0, false},
		{"MemTotal: 0 kB\nMemAvailable: 0 kB\n", 0, 0, true},
		{"MemTotal: 1 kB\nMemAvailable: 2 kB\n", 1024, 1024, false},
		{"MemFree: 1 kB\n", 0, 0, true},
		{"garbage\nMemTotal: 10 kB\n", 10 * 1024, 0, false},
	}
	for i, tc := range cases {
		total, avail, err := parseMeminfo([]byte(tc.in))
		if (err != nil) != tc.wantErr {
			t.Fatalf("case %d: err=%v wantErr=%v", i, err, tc.wantErr)
		}
		if total != tc.wantTotal || avail != tc.wantAvail {
			t.Errorf("case %d: got total=%d avail=%d, want %d/%d", i, total, avail, tc.wantTotal, tc.wantAvail)
		}
	}
}

func TestParseLoadAndUptimeEdgeCases(t *testing.T) {
	if v, err := parseLoadavg([]byte("  0.42 0.31\n")); err != nil || v != 0.42 {
		t.Fatalf("loadavg got %v, %v", v, err)
	}
	if _, err := parseLoadavg([]byte("  \n")); err == nil {
		t.Fatal("empty loadavg should fail")
	}
	if _, err := parseLoadavg([]byte("x y\n")); err == nil {
		t.Fatal("invalid loadavg should fail")
	}
	for _, bad := range []string{"NaN 0 0\n", "Inf 0 0\n", "-Inf 0 0\n"} {
		if _, err := parseLoadavg([]byte(bad)); err == nil {
			t.Fatalf("non-finite loadavg %q should fail", bad)
		}
	}
	if v, err := parseUptime([]byte("12345.99 100.00\n")); err != nil || v != 12345 {
		t.Fatalf("uptime got %v, %v", v, err)
	}
	if _, err := parseUptime([]byte("-1 2\n")); err == nil {
		t.Fatal("negative uptime should fail")
	}
	if _, err := parseUptime([]byte("abc 2\n")); err == nil {
		t.Fatal("invalid uptime should fail")
	}
	for _, bad := range []string{"NaN 1\n", "Inf 1\n", "-Inf 1\n", "1e30 1\n"} {
		if _, err := parseUptime([]byte(bad)); err == nil {
			t.Fatalf("out-of-range uptime %q should fail", bad)
		}
	}
}

func TestParseMeminfoRejectsOverflow(t *testing.T) {
	// Values that would overflow when converted from kB to bytes are ignored,
	// so MemTotal is treated as missing instead of becoming a wrapped number.
	for _, bad := range []string{
		"MemTotal: 18014398509481984 kB\nMemAvailable: 0 kB\n",
		"MemTotal: 18446744073709551615 kB\nMemAvailable: 0 kB\n",
	} {
		if _, _, err := parseMeminfo([]byte(bad)); err == nil {
			t.Fatalf("parseMeminfo(%q) should fail", bad)
		}
	}
	total, avail, err := parseMeminfo([]byte("MemTotal: 1000 kB\nMemAvailable: 18446744073709551615 kB\nMemFree: 100 kB\n"))
	if err != nil || total != 1000*1024 || avail != 100*1024 {
		t.Fatalf("absurd MemAvailable should be ignored: total=%d avail=%d err=%v", total, avail, err)
	}
}

func TestReadAllFDCap(t *testing.T) {
	f, err := os.CreateTemp(t.TempDir(), "proc-big-*")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if err := f.Truncate(maxProcFileBytes + 1); err != nil {
		t.Fatal(err)
	}
	if _, err := readAllFD(int(f.Fd()), make([]byte, 0, 4096)); err == nil || !strings.Contains(err.Error(), "too large") {
		t.Fatalf("oversized proc file should error, got %v", err)
	}

	small := filepath.Join(t.TempDir(), "proc-small")
	if err := os.WriteFile(small, []byte("ok"), 0o600); err != nil {
		t.Fatal(err)
	}
	sf, err := os.Open(small)
	if err != nil {
		t.Fatal(err)
	}
	defer sf.Close()
	data, err := readAllFD(int(sf.Fd()), make([]byte, 0, 4096))
	if err != nil || string(data) != "ok" {
		t.Fatalf("small read: data=%q err=%v", data, err)
	}
}

func TestTopProcessesMatchesSort(t *testing.T) {
	rng := rand.New(rand.NewSource(42))
	cpuVals := []float64{0, 1.25, 2.5, 10, 100}
	memVals := []int64{0, 4096, 8192, 1 << 20}
	for trial := 0; trial < 300; trial++ {
		n := rng.Intn(25)
		var names []byte
		cands := make([]procCandidate, 0, n)
		for i := 0; i < n; i++ {
			name := fmt.Sprintf("proc-%d-(%d)", trial, i)
			off := uint32(len(names))
			names = append(names, name...)
			cands = append(cands, procCandidate{
				nameOff: off,
				nameLen: uint32(len(name)),
				pid:     100 + i,
				cpu:     cpuVals[rng.Intn(len(cpuVals))],
				mem:     memVals[rng.Intn(len(memVals))],
			})
		}
		// Shuffle candidate order; result must only depend on the comparator.
		rng.Shuffle(len(cands), func(i, j int) { cands[i], cands[j] = cands[j], cands[i] })

		all := make([]Process, len(cands))
		for i, c := range cands {
			all[i] = Process{Name: string(names[c.nameOff : c.nameOff+c.nameLen]), PID: c.pid, CPU: c.cpu, Mem: c.mem}
		}
		wantCPU := append([]Process(nil), all...)
		sort.Slice(wantCPU, func(i, j int) bool {
			if wantCPU[i].CPU != wantCPU[j].CPU {
				return wantCPU[i].CPU > wantCPU[j].CPU
			}
			if wantCPU[i].Mem != wantCPU[j].Mem {
				return wantCPU[i].Mem > wantCPU[j].Mem
			}
			return wantCPU[i].PID < wantCPU[j].PID
		})
		if len(wantCPU) > 5 {
			wantCPU = wantCPU[:5]
		}
		wantMem := append([]Process(nil), all...)
		sort.Slice(wantMem, func(i, j int) bool {
			if wantMem[i].Mem != wantMem[j].Mem {
				return wantMem[i].Mem > wantMem[j].Mem
			}
			if wantMem[i].CPU != wantMem[j].CPU {
				return wantMem[i].CPU > wantMem[j].CPU
			}
			return wantMem[i].PID < wantMem[j].PID
		})
		if len(wantMem) > 5 {
			wantMem = wantMem[:5]
		}
		if wantCPU == nil {
			wantCPU = []Process{}
		}
		if wantMem == nil {
			wantMem = []Process{}
		}
		gotCPU, gotMem := topProcesses(cands, names)
		if !reflect.DeepEqual(gotCPU, wantCPU) || !reflect.DeepEqual(gotMem, wantMem) {
			t.Fatalf("trial %d: got cpu=%+v mem=%+v, want cpu=%+v mem=%+v", trial, gotCPU, gotMem, wantCPU, wantMem)
		}
	}
	gotCPU, gotMem := topProcesses(nil, nil)
	if gotCPU == nil || gotMem == nil || len(gotCPU) != 0 || len(gotMem) != 0 {
		t.Fatalf("empty input should return non-nil empty slices, got %#v %#v", gotCPU, gotMem)
	}
}

func writeProcFixtureFiles(t *testing.T, dir, stat string) {
	t.Helper()
	write := func(name, content string) {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("stat", stat)
	write("meminfo", "MemTotal:       1000000 kB\nMemFree:         100000 kB\nMemAvailable:    400000 kB\n")
	write("loadavg", "0.42 0.31 0.25 1/234 5678\n")
	write("uptime", "12345.67 999.00\n")
}

func writePidStat(t *testing.T, dir string, pid int, content string) {
	t.Helper()
	pdir := filepath.Join(dir, strconv.Itoa(pid))
	if err := os.MkdirAll(pdir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(pdir, "stat"), []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestCollectorFixtureMatchesReference(t *testing.T) {
	const (
		cores    = 4
		pageSize = 4096
	)
	dir := t.TempDir()
	// Aggregate CPU after cycle 1: total=1620, idle=950.
	writeProcFixtureFiles(t, dir, "cpu  600 20 30 900 50 5 5 10 999 999\ncpu0 300 10 15 450 25 2 2 5 0 0\n")

	prev := map[int]uint64{}
	nextTicks := map[int]uint64{}
	names := []string{"init", "my (weird) proc", "worker one", "a)b(c", "db", "cache", "net", "disk"}
	// Create enough processes (40) to exercise top-5 selection and ties.
	for i := 0; i < 40; i++ {
		pid := 1000 + i
		utime := uint64(10 + (i%7)*5)
		stime := uint64(5 + (i%3)*5)
		rss := int64(100 + (i%5)*50) // deliberate RSS ties
		if i%11 == 0 {
			rss = 1000 // deliberate top overlap
		}
		writePidStat(t, dir, pid, makeStatLine(pid, names[i%len(names)]+fmt.Sprintf("-%d", i), utime, stime, rss))
		ticks := utime + stime
		nextTicks[pid] = ticks
		if i%2 == 0 {
			prev[pid] = ticks - 5
		}
	}
	prev[9999] = 12345 // disappeared before the first report

	// Entries that must be ignored or tolerated.
	if err := os.WriteFile(filepath.Join(dir, "123"), []byte("not a dir"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(dir, "self"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(dir, "3000"), 0o755); err != nil { // missing stat
		t.Fatal(err)
	}
	writePidStat(t, dir, 3001, "garbage")
	writePidStat(t, dir, 3002, "")

	c := &Collector{
		cores:       cores,
		pageSize:    pageSize,
		procPath:    dir,
		prevCPU:     cpuSample{total: 1000, idle: 600},
		prevProc:    prev,
		hasBaseline: true,
	}
	wantPrev := make(map[int]uint64, len(prev))
	for k, v := range prev {
		wantPrev[k] = v
	}
	deltaTotal := uint64(1620 - 1000) // 620

	m, err := c.Collect()
	if err != nil {
		t.Fatal(err)
	}
	wantCPU, wantMem := refCollectProcesses(dir, wantPrev, deltaTotal, cores, pageSize)
	if !reflect.DeepEqual(m.TopCPU, wantCPU) || !reflect.DeepEqual(m.TopMem, wantMem) {
		t.Fatalf("top lists mismatch:\n got cpu=%+v\nwant cpu=%+v\n got mem=%+v\nwant mem=%+v",
			m.TopCPU, wantCPU, m.TopMem, wantMem)
	}
	if m.CPU != 43.55 {
		t.Fatalf("CPU = %v, want 43.55", m.CPU)
	}
	if m.Mem != 60 || m.MemUsed != 600000*1024 || m.MemTotal != 1000000*1024 {
		t.Fatalf("memory metrics wrong: %+v", m)
	}
	if m.Load1 != 0.42 || m.Uptime != 12345 || m.Cores != cores {
		t.Fatalf("load/uptime/cores wrong: %+v", m)
	}
	if len(c.prevProc) != len(nextTicks) {
		t.Fatalf("prevProc has %d entries, want %d", len(c.prevProc), len(nextTicks))
	}
	for pid, ticks := range nextTicks {
		if got, ok := c.prevProc[pid]; !ok || got != ticks {
			t.Fatalf("prevProc[%d] = %d, %v; want %d", pid, got, ok, ticks)
		}
	}
	if _, ok := c.prevProc[9999]; ok {
		t.Fatal("disappeared pid retained in prevProc")
	}

	// Cycle 2: one process disappears, a new one appears, CPU ticks advance and
	// the aggregate CPU line changes.
	if err := os.RemoveAll(filepath.Join(dir, "1000")); err != nil {
		t.Fatal(err)
	}
	delete(nextTicks, 1000)
	oldPrev := make(map[int]uint64, len(c.prevProc))
	for pid, ticks := range c.prevProc {
		oldPrev[pid] = ticks
	}
	writeProcFixtureFiles(t, dir, "cpu  700 20 30 900 50 5 5 10 999 999\n") // total 1720 (+100), idle 950 (+0)
	for i := 1; i < 40; i++ {
		pid := 1000 + i
		oldTicks := nextTicks[pid]
		newTicks := oldTicks + uint64(i%4+1)
		writePidStat(t, dir, pid, makeStatLine(pid, names[i%len(names)]+fmt.Sprintf("-%d", i), newTicks, 0, int64(50+i*10)))
		nextTicks[pid] = newTicks
	}
	writePidStat(t, dir, 4000, makeStatLine(4000, "newcomer", 50, 0, 500))
	nextTicks[4000] = 50

	m2, err := c.Collect()
	if err != nil {
		t.Fatal(err)
	}
	wantCPU, wantMem = refCollectProcesses(dir, oldPrev, 100, cores, pageSize)
	if !reflect.DeepEqual(m2.TopCPU, wantCPU) || !reflect.DeepEqual(m2.TopMem, wantMem) {
		t.Fatalf("cycle 2 top lists mismatch:\n got cpu=%+v\nwant cpu=%+v\n got mem=%+v\nwant mem=%+v",
			m2.TopCPU, wantCPU, m2.TopMem, wantMem)
	}
	if m2.CPU != 100 {
		t.Fatalf("cycle 2 CPU = %v, want 100", m2.CPU)
	}
	if _, ok := c.prevProc[1000]; ok {
		t.Fatal("removed pid retained after second collection")
	}
	if _, ok := c.prevProc[4000]; !ok {
		t.Fatal("new pid missing from prevProc")
	}
}

func TestCollectorFixtureBaseline(t *testing.T) {
	dir := t.TempDir()
	writeProcFixtureFiles(t, dir, "cpu  100 20 30 800 50 5 5 10 0 0\n")
	writePidStat(t, dir, 1, makeStatLine(1, "init", 10, 5, 100))
	writePidStat(t, dir, 2, makeStatLine(2, "worker", 20, 5, 200))

	c := &Collector{cores: 2, pageSize: 4096, procPath: dir}
	m, err := c.Collect()
	if err != nil {
		t.Fatal(err)
	}
	if !c.hasBaseline {
		t.Fatal("baseline flag not set")
	}
	if m.CPU != 0 {
		t.Fatalf("static fixture CPU = %v, want 0", m.CPU)
	}
	// The directory is scanned for the baseline and again for the report; if
	// the second getdents pass does not rewind, these lists would be empty.
	if len(m.TopCPU) != 2 || len(m.TopMem) != 2 {
		t.Fatalf("baseline report lost processes: cpu=%d mem=%d", len(m.TopCPU), len(m.TopMem))
	}
	for _, p := range m.TopCPU {
		if p.CPU != 0 {
			t.Fatalf("baseline process CPU = %+v, want 0 on static fixture", p)
		}
	}
	m2, err := c.Collect()
	if err != nil {
		t.Fatal(err)
	}
	if len(m2.TopCPU) != 2 || m2.CPU != 0 {
		t.Fatalf("second report invalid: %+v", m2)
	}
}

func TestCollectorRestrictedProcFallback(t *testing.T) {
	dir := t.TempDir()
	writeProcFixtureFiles(t, dir, "cpu  100 20 30 800 50 5 5 10 0 0\n")
	c := &Collector{
		cores:    2,
		pageSize: 4096,
		procPath: dir,
		prevProc: map[int]uint64{1: 5},
		curProc:  map[int]uint64{2: 6},
	}
	c.ensureBuffers()
	// Directory fd unavailable: fixed proc files are read by absolute path.
	data, err := c.readProcFile(-1, nil, "loadavg")
	if err != nil || !strings.HasPrefix(string(data), "0.42") {
		t.Fatalf("fallback read got %q, %v", data, err)
	}
	// And process collection degrades to empty lists, dropping stale deltas.
	cpu, mem := c.collectProcesses(-1, 100)
	if cpu == nil || mem == nil || len(cpu) != 0 || len(mem) != 0 {
		t.Fatalf("fallback collect got %#v %#v", cpu, mem)
	}
	if len(c.prevProc) != 0 {
		t.Fatalf("stale prevProc kept on fallback: %+v", c.prevProc)
	}
}

func TestCollectorBuffersReused(t *testing.T) {
	dir := t.TempDir()
	writeProcFixtureFiles(t, dir, "cpu  100 20 30 800 50 5 5 10 0 0\n")
	for i := 0; i < 64; i++ {
		pid := 1000 + i
		writePidStat(t, dir, pid, makeStatLine(pid, fmt.Sprintf("svc-%d", i), uint64(10+i), uint64(i), int64(100+i)))
	}
	c := &Collector{
		cores:       2,
		pageSize:    4096,
		procPath:    dir,
		prevCPU:     cpuSample{total: 100, idle: 50},
		hasBaseline: true,
	}
	var capBuf, capNames, capCands, dirLen, prevLen int
	for i := 0; i < 300; i++ {
		if _, err := c.Collect(); err != nil {
			t.Fatal(err)
		}
		if i == 10 {
			capBuf, capNames, capCands = cap(c.buf), cap(c.names), cap(c.candidates)
			dirLen, prevLen = len(c.dirBuf), len(c.prevProc)
		}
	}
	if cap(c.buf) != capBuf || cap(c.names) != capNames || cap(c.candidates) != capCands ||
		len(c.dirBuf) != dirLen || len(c.prevProc) != prevLen {
		t.Fatalf("collector state grew across cycles: buf %d->%d names %d->%d candidates %d->%d dirBuf %d->%d prevProc %d->%d",
			capBuf, cap(c.buf), capNames, cap(c.names), capCands, cap(c.candidates), dirLen, len(c.dirBuf), prevLen, len(c.prevProc))
	}
	if cap(c.buf) > 8192 || cap(c.names) > 8192 {
		t.Fatalf("unexpected retained scratch capacity: buf=%d names=%d", cap(c.buf), cap(c.names))
	}
}

func TestReadAllFDReadsLargeFiles(t *testing.T) {
	// A short read ends the file early; files larger than the scratch buffer
	// must keep reading until the final short read, including exact capacity
	// multiples where the reader has to grow the buffer.
	for _, size := range []int{0, 1, 4095, 4096, 4097, 20000, 8192} {
		data := make([]byte, size)
		for i := range data {
			data[i] = byte('a' + i%26)
		}
		path := filepath.Join(t.TempDir(), "file")
		if err := os.WriteFile(path, data, 0o600); err != nil {
			t.Fatal(err)
		}
		f, err := os.Open(path)
		if err != nil {
			t.Fatal(err)
		}
		got, rerr := readAllFD(int(f.Fd()), make([]byte, 0, 4096))
		_ = f.Close()
		if rerr != nil {
			t.Fatalf("size %d: %v", size, rerr)
		}
		if !bytes.Equal(got, data) {
			t.Fatalf("size %d: read %d bytes, content mismatch", size, len(got))
		}
	}
}

func TestReadAllFDStopsOnShortRead(t *testing.T) {
	// A short read is treated as EOF, so the reader must not issue another
	// read() (which would block here) or every proc file would cost two reads.
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	defer w.Close()
	if _, err := w.Write([]byte("hello")); err != nil {
		t.Fatal(err)
	}
	type result struct {
		data []byte
		err  error
	}
	done := make(chan result, 1)
	go func() {
		data, err := readAllFD(int(r.Fd()), make([]byte, 0, 4096))
		done <- result{data, err}
	}()
	select {
	case res := <-done:
		if res.err != nil || !bytes.Equal(res.data, []byte("hello")) {
			t.Fatalf("readAllFD = %q, %v", res.data, res.err)
		}
	case <-time.After(2 * time.Second):
		_ = w.Close()
		t.Fatal("readAllFD waited for EOF after a short read")
	}
}

func BenchmarkCollectorCollectFixture(b *testing.B) {
	const nprocs = 256
	dir := b.TempDir()
	writeProcFixture := func() {
		if err := os.WriteFile(filepath.Join(dir, "stat"), []byte("cpu  600 20 30 900 50 5 5 10 0 0\n"), 0o644); err != nil {
			b.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "meminfo"), []byte("MemTotal:       1000000 kB\nMemAvailable:    400000 kB\n"), 0o644); err != nil {
			b.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "loadavg"), []byte("0.42 0.31 0.25 1/234 5678\n"), 0o644); err != nil {
			b.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "uptime"), []byte("12345.67 999.00\n"), 0o644); err != nil {
			b.Fatal(err)
		}
	}
	writeProcFixture()
	for i := 0; i < nprocs; i++ {
		pid := 1000 + i
		pdir := filepath.Join(dir, strconv.Itoa(pid))
		if err := os.MkdirAll(pdir, 0o755); err != nil {
			b.Fatal(err)
		}
		line := makeStatLine(pid, fmt.Sprintf("worker-%d (svc)", i), uint64(10+i%17), uint64(i%7), int64(100+i%50*10))
		if err := os.WriteFile(filepath.Join(pdir, "stat"), []byte(line), 0o644); err != nil {
			b.Fatal(err)
		}
	}
	c := &Collector{cores: 4, pageSize: 4096, procPath: dir}
	if _, err := c.Collect(); err != nil {
		b.Fatal(err)
	}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, err := c.Collect(); err != nil {
			b.Fatal(err)
		}
	}
}
