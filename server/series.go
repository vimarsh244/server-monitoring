package main

import (
	"context"
	"fmt"
	"math"
	"sort"
	"strconv"
	"strings"
)

type SeriesPoint struct {
	T    int64   `json:"t"`
	CPU  float64 `json:"cpu"`
	Mem  float64 `json:"mem"`
	Disk float64 `json:"disk"`
	Load float64 `json:"load"`
	N    int     `json:"n"`
}

type Series struct {
	Range  string        `json:"range"`
	Step   int64         `json:"step"`
	Since  int64         `json:"since"`
	Until  int64         `json:"until"`
	Points []SeriesPoint `json:"points"`
}

type Spark struct {
	CPU  []float64 `json:"cpu"`
	Mem  []float64 `json:"mem"`
	Disk []float64 `json:"disk"`
}

const daySeconds int64 = 24 * 60 * 60

// RangeOption is a preset chart window offered by the API. Only windows that
// fit inside the hub's current retention setting are returned.
type RangeOption struct {
	Key     string `json:"key"`
	Label   string `json:"label"`
	Seconds int64  `json:"seconds"`
}

// Grid windows that are always available regardless of retention.
var fixedRanges = []RangeOption{
	{Key: "15m", Label: "15m", Seconds: 15 * 60},
	{Key: "1h", Label: "1h", Seconds: 60 * 60},
	{Key: "6h", Label: "6h", Seconds: 6 * 60 * 60},
	{Key: "24h", Label: "24h", Seconds: daySeconds},
}

// Day-based presets that are added when retention covers them.
var dayPresets = []int{7, 30, 90, 180, 365}

// availableRanges builds the chart range buttons for a retention setting.
// It always includes 15m, 1h, 6h and 24h, adds standard day presets up to the
// retention window, and includes the full retention window itself when it is
// longer than 30 days and not already a preset (for example "45d"). Forever
// (0) exposes every preset through 365d.
func availableRanges(retentionDays int) []RangeOption {
	unlimited := retentionDays == retentionForever
	if !unlimited && retentionDays < 1 {
		retentionDays = 1
	}
	maxSpan := int64(retentionDays) * daySeconds
	out := make([]RangeOption, 0, len(fixedRanges)+len(dayPresets)+1)
	for _, r := range fixedRanges {
		if unlimited || r.Seconds <= maxSpan {
			out = append(out, r)
		}
	}
	hasFullWindow := false
	for _, days := range dayPresets {
		span := int64(days) * daySeconds
		if !unlimited && span > maxSpan {
			break
		}
		// Avoid duplicating a grid window such as 24h when retention is one day.
		if days == 1 {
			continue
		}
		out = append(out, RangeOption{Key: fmt.Sprintf("%dd", days), Label: fmt.Sprintf("%dd", days), Seconds: span})
		if !unlimited && span == maxSpan {
			hasFullWindow = true
		}
	}
	if !unlimited && retentionDays > 30 && !hasFullWindow {
		out = append(out, RangeOption{
			Key:     fmt.Sprintf("%dd", retentionDays),
			Label:   fmt.Sprintf("%dd", retentionDays),
			Seconds: maxSpan,
		})
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Seconds < out[j].Seconds })
	return out
}

// parseRangeKey accepts 15m, 1h, 6h, 24h and canonical day ranges such as 7d,
// 45d or 365d. Other values (for example "2h") are rejected.
func parseRangeKey(key string) (int64, bool) {
	for _, r := range fixedRanges {
		if r.Key == key {
			return r.Seconds, true
		}
	}
	if !strings.HasSuffix(key, "d") {
		return 0, false
	}
	days, err := strconv.Atoi(strings.TrimSuffix(key, "d"))
	if err != nil || days < 1 || days > 365 {
		return 0, false
	}
	if key != fmt.Sprintf("%dd", days) { // reject leading zeros or a plus sign
		return 0, false
	}
	return int64(days) * daySeconds, true
}

// resolveRange turns a requested preset key into a window ending at now. A
// valid range longer than the retention window is clamped to the full
// retention window, so stale bookmarks or an older UI still work. Forever (0)
// keeps the requested window without a finite cutoff.
func resolveRange(key string, retentionDays int, now int64) (label string, since, until int64, ok bool) {
	span, valid := parseRangeKey(key)
	if !valid {
		return "", 0, 0, false
	}
	if retentionDays == retentionForever {
		return key, now - span, now, true
	}
	if retentionDays < 1 {
		retentionDays = 1
	}
	if maxSpan := int64(retentionDays) * daySeconds; span > maxSpan {
		span = maxSpan
		return fmt.Sprintf("%dd", retentionDays), now - span, now, true
	}
	return key, now - span, now, true
}

// resolveCustomRange validates and clamps a drag-selected window [from, to].
// Windows cannot extend past now or before the retention boundary. Forever (0)
// has no retention cutoff; windows are clamped to [0, now].
func resolveCustomRange(from, to int64, retentionDays int, now int64) (int64, int64, bool) {
	var earliest int64
	if retentionDays != retentionForever {
		if retentionDays < 1 {
			retentionDays = 1
		}
		earliest = now - int64(retentionDays)*daySeconds
		if earliest < 0 {
			earliest = 0
		}
	}
	if to > now {
		to = now
	}
	if from < earliest {
		from = earliest
	}
	if from >= to {
		return 0, 0, false
	}
	return from, to, true
}

// niceSteps are chart bucket sizes in seconds. Pick the smallest one that
// keeps a series under maxPoints.
var niceSteps = []int64{5, 10, 15, 30, 60, 120, 300, 600, 900, 1800, 3600, 7200, 14400, 21600, 43200, 86400}

func chooseStep(span int64, maxPoints int) int64 {
	if span <= 0 || maxPoints <= 0 {
		return 30
	}
	minStep := (span + int64(maxPoints) - 1) / int64(maxPoints)
	for _, s := range niceSteps {
		if s >= minStep {
			return s
		}
	}
	return ((minStep + 86399) / 86400) * 86400
}

const seriesGroupSQL = `
	SELECT (ts / ?1) * ?1 AS bucket, AVG(cpu), AVG(mem), AVG(disk), AVG(load1), COUNT(*)
	FROM reports
	WHERE device_id = ?2 AND ts >= ?3 AND ts <= ?4
	GROUP BY bucket
	ORDER BY bucket ASC`

// seriesScanSQL reads the covering index in timestamp order without SQL
// grouping. For short windows the rows arrive already sorted by bucket, so
// aggregating them in Go avoids SQLite's temp B-tree for GROUP BY; the Go scan
// is about 1.5-2.5x faster than the GROUP BY query for those spans.
const seriesScanSQL = `
	SELECT ts, cpu, mem, disk, load1
	FROM reports
	WHERE device_id = ?1 AND ts >= ?2 AND ts <= ?3
	ORDER BY ts`

// sparkScanSQL is the lighter overview sparkline scan: it reads only the
// three metrics the sparkline plots (no load, no counts).
const sparkScanSQL = `
	SELECT ts, cpu, mem, disk
	FROM reports
	WHERE device_id = ?1 AND ts >= ?2 AND ts <= ?3
	ORDER BY ts`

// seriesRangeScanThreshold is the bucket size (seconds) from which a range
// scan per bucket beats one GROUP BY over the whole window. With the default
// 30s reporting interval, step >= 600 means at least ~20 reports per bucket,
// which is where avoiding SQLite's temp B-tree for GROUP BY starts to win.
// Smaller bucket sizes use an ordered covering-index scan aggregated in Go.
const seriesRangeScanThreshold = 600

// seriesUnionMaxBuckets bounds the number of UNION ALL arms in the range-scan
// query (SQLite's SQLITE_MAX_COMPOUND_SELECT defaults to 500). chooseStep with
// maxPoints=180 keeps real requests well below this; anything larger falls
// back to GROUP BY.
const seriesUnionMaxBuckets = 256

func useRangeScanSeries(step int64) bool {
	return step >= seriesRangeScanThreshold
}

// seriesUnionSQL builds one aggregate SELECT per bucket. Each arm does an
// index range scan over its own bucket, so SQLite never has to maintain a
// temp B-tree of every report row the way GROUP BY over an expression does.
// The ordinal column keeps the output explicitly in bucket order.
func seriesUnionSQL(buckets int) string {
	var b strings.Builder
	b.Grow(buckets * 210)
	for i := 0; i < buckets; i++ {
		if i > 0 {
			b.WriteString(" UNION ALL ")
		}
		lo := 2 + 2*i
		fmt.Fprintf(&b,
			`SELECT %d AS ord, COALESCE(SUM(cpu), 0), COALESCE(SUM(mem), 0), COALESCE(SUM(disk), 0), COALESCE(SUM(load1), 0), COUNT(*) `+
				`FROM reports WHERE device_id = ?1 AND ts >= ?%d AND ts <= ?%d`,
			i, lo, lo+1)
	}
	b.WriteString(" ORDER BY 1")
	return b.String()
}

// QuerySeries returns bucket averages for a machine. The bucket grid is
// anchored to the Unix epoch so results stay stable as time moves.
func (s *Store) QuerySeries(ctx context.Context, deviceID string, since, until, step int64) ([]SeriesPoint, error) {
	if step <= 0 || until < since {
		return []SeriesPoint{}, nil
	}
	first := (since / step) * step
	buckets := int((until-first)/step) + 1
	// Pre-1970 timestamps (negative ts) round toward zero in SQLite's integer
	// division, which does not match a simple floor grid; keep those on the
	// GROUP BY path.
	if since >= 0 && useRangeScanSeries(step) && buckets > 0 && buckets <= seriesUnionMaxBuckets {
		return s.querySeriesRangeScan(ctx, deviceID, since, until, step, first, buckets)
	}
	if since >= 0 && !useRangeScanSeries(step) {
		return s.querySeriesScan(ctx, deviceID, since, until, step)
	}
	return s.querySeriesGroupBy(ctx, deviceID, since, until, step)
}

// querySeriesScan aggregates one device's series in Go from the covering index
// in (ts) order. It matches the GROUP BY contract (epoch-aligned buckets,
// averages rounded to two decimals, empty buckets dropped) for non-negative
// timestamps; pre-1970 windows stay on the SQL path.
func (s *Store) querySeriesScan(ctx context.Context, deviceID string, since, until, step int64) ([]SeriesPoint, error) {
	stmt, err := s.prepared(ctx, "series:scan", seriesScanSQL)
	if err != nil {
		return nil, err
	}
	rows, err := stmt.QueryContext(ctx, deviceID, since, until)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	points := []SeriesPoint{}
	var bucket int64
	var n int
	var sumCPU, sumMem, sumDisk, sumLoad float64
	have := false
	flush := func() {
		if !have {
			return
		}
		nf := float64(n)
		points = append(points, SeriesPoint{
			T:    bucket,
			CPU:  round2(sumCPU / nf),
			Mem:  round2(sumMem / nf),
			Disk: round2(sumDisk / nf),
			Load: round2(sumLoad / nf),
			N:    n,
		})
		sumCPU, sumMem, sumDisk, sumLoad, n = 0, 0, 0, 0, 0
	}
	for rows.Next() {
		var ts int64
		var cpu, mem, disk, load float64
		if err := rows.Scan(&ts, &cpu, &mem, &disk, &load); err != nil {
			return nil, err
		}
		b := (ts / step) * step
		if !have || b != bucket {
			flush()
			bucket = b
			have = true
		}
		n++
		sumCPU += cpu
		sumMem += mem
		sumDisk += disk
		sumLoad += load
	}
	flush()
	return points, rows.Err()
}

func (s *Store) querySeriesGroupBy(ctx context.Context, deviceID string, since, until, step int64) ([]SeriesPoint, error) {
	stmt, err := s.prepared(ctx, "series:group", seriesGroupSQL)
	if err != nil {
		return nil, err
	}
	rows, err := stmt.QueryContext(ctx, step, deviceID, since, until)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	points := []SeriesPoint{}
	for rows.Next() {
		var p SeriesPoint
		if err := rows.Scan(&p.T, &p.CPU, &p.Mem, &p.Disk, &p.Load, &p.N); err != nil {
			return nil, err
		}
		p.CPU = round2(p.CPU)
		p.Mem = round2(p.Mem)
		p.Disk = round2(p.Disk)
		p.Load = round2(p.Load)
		points = append(points, p)
	}
	return points, rows.Err()
}

func (s *Store) querySeriesRangeScan(ctx context.Context, deviceID string, since, until, step, first int64, buckets int) ([]SeriesPoint, error) {
	stmt, err := s.prepared(ctx, "series:range:"+strconv.Itoa(buckets), seriesUnionSQL(buckets))
	if err != nil {
		return nil, err
	}
	args := make([]any, 0, 1+2*buckets)
	args = append(args, deviceID)
	for i := 0; i < buckets; i++ {
		lo := first + int64(i)*step
		hi := lo + step - 1
		if lo < since {
			lo = since
		}
		if hi > until {
			hi = until
		}
		args = append(args, lo, hi)
	}
	rows, err := stmt.QueryContext(ctx, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	points := make([]SeriesPoint, 0, buckets)
	for rows.Next() {
		var p SeriesPoint
		var ord int
		var cpu, mem, disk, load float64
		if err := rows.Scan(&ord, &cpu, &mem, &disk, &load, &p.N); err != nil {
			return nil, err
		}
		if p.N == 0 || ord < 0 || ord >= buckets {
			continue
		}
		n := float64(p.N)
		p.T = first + int64(ord)*step
		p.CPU = round2(cpu / n)
		p.Mem = round2(mem / n)
		p.Disk = round2(disk / n)
		p.Load = round2(load / n)
		points = append(points, p)
	}
	return points, rows.Err()
}

// QuerySpark returns the overview sparkline series for one machine using the
// ordered covering-index scan, reading only cpu/mem/disk. Windows that take
// the SQL range-scan path or pre-1970 timestamps fall back to QuerySeries so
// the sparkline stays identical to the main series contract.
func (s *Store) QuerySpark(ctx context.Context, deviceID string, since, until, step int64) (*Spark, error) {
	if step <= 0 || until < since {
		return &Spark{CPU: []float64{}, Mem: []float64{}, Disk: []float64{}}, nil
	}
	if since < 0 || useRangeScanSeries(step) {
		points, err := s.QuerySeries(ctx, deviceID, since, until, step)
		if err != nil {
			return nil, err
		}
		return sparkFromSeries(points), nil
	}
	stmt, err := s.prepared(ctx, "spark:scan", sparkScanSQL)
	if err != nil {
		return nil, err
	}
	rows, err := stmt.QueryContext(ctx, deviceID, since, until)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	buckets := int((until-(since/step)*step)/step) + 1
	if buckets < 1 || buckets > 512 {
		buckets = 16
	}
	sp := &Spark{
		CPU:  make([]float64, 0, buckets),
		Mem:  make([]float64, 0, buckets),
		Disk: make([]float64, 0, buckets),
	}
	var bucket int64
	var n int
	var sumCPU, sumMem, sumDisk float64
	have := false
	flush := func() {
		if !have {
			return
		}
		nf := float64(n)
		sp.CPU = append(sp.CPU, round2(sumCPU/nf))
		sp.Mem = append(sp.Mem, round2(sumMem/nf))
		sp.Disk = append(sp.Disk, round2(sumDisk/nf))
		sumCPU, sumMem, sumDisk, n = 0, 0, 0, 0
	}
	for rows.Next() {
		var ts int64
		var cpu, mem, disk float64
		if err := rows.Scan(&ts, &cpu, &mem, &disk); err != nil {
			return nil, err
		}
		b := (ts / step) * step
		if !have || b != bucket {
			flush()
			bucket = b
			have = true
		}
		n++
		sumCPU += cpu
		sumMem += mem
		sumDisk += disk
	}
	flush()
	return sp, rows.Err()
}

func (s *Store) GetSeries(ctx context.Context, deviceID, rangeKey string, since, until int64) (Series, error) {
	step := chooseStep(until-since, 180)
	points, err := s.QuerySeries(ctx, deviceID, since, until, step)
	if err != nil {
		return Series{}, err
	}
	return Series{Range: rangeKey, Step: step, Since: since, Until: until, Points: points}, nil
}

func sparkFromSeries(points []SeriesPoint) *Spark {
	sp := &Spark{
		CPU:  make([]float64, 0, len(points)),
		Mem:  make([]float64, 0, len(points)),
		Disk: make([]float64, 0, len(points)),
	}
	for _, p := range points {
		sp.CPU = append(sp.CPU, p.CPU)
		sp.Mem = append(sp.Mem, p.Mem)
		sp.Disk = append(sp.Disk, p.Disk)
	}
	return sp
}

func round2(v float64) float64 {
	return math.Round(v*100) / 100
}
