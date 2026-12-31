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
// longer than 30 days and not already a preset (for example "45d").
func availableRanges(retentionDays int) []RangeOption {
	if retentionDays < 1 {
		retentionDays = 1
	}
	maxSpan := int64(retentionDays) * daySeconds
	out := make([]RangeOption, 0, len(fixedRanges)+len(dayPresets)+1)
	for _, r := range fixedRanges {
		if r.Seconds <= maxSpan {
			out = append(out, r)
		}
	}
	hasFullWindow := false
	for _, days := range dayPresets {
		span := int64(days) * daySeconds
		if span > maxSpan {
			break
		}
		// Avoid duplicating a grid window such as 24h when retention is one day.
		if days == 1 {
			continue
		}
		out = append(out, RangeOption{Key: fmt.Sprintf("%dd", days), Label: fmt.Sprintf("%dd", days), Seconds: span})
		if span == maxSpan {
			hasFullWindow = true
		}
	}
	if retentionDays > 30 && !hasFullWindow {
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
// retention window, so stale bookmarks or an older UI still work.
func resolveRange(key string, retentionDays int, now int64) (label string, since, until int64, ok bool) {
	span, valid := parseRangeKey(key)
	if !valid {
		return "", 0, 0, false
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
// Windows cannot extend past now or before the retention boundary.
func resolveCustomRange(from, to int64, retentionDays int, now int64) (int64, int64, bool) {
	if retentionDays < 1 {
		retentionDays = 1
	}
	earliest := now - int64(retentionDays)*daySeconds
	if earliest < 0 {
		earliest = 0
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

// QuerySeries returns bucket averages for a machine. The bucket grid is
// anchored to the Unix epoch so results stay stable as time moves.
func (s *Store) QuerySeries(ctx context.Context, deviceID string, since, until, step int64) ([]SeriesPoint, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT (ts / ?) * ? AS bucket, AVG(cpu), AVG(mem), AVG(disk), AVG(load1), COUNT(*)
		FROM reports
		WHERE device_id = ? AND ts >= ? AND ts <= ?
		GROUP BY bucket
		ORDER BY bucket ASC`, step, step, deviceID, since, until)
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

func (s *Store) GetSeries(ctx context.Context, deviceID, rangeKey string, since, until int64) (Series, error) {
	step := chooseStep(until-since, 180)
	points, err := s.QuerySeries(ctx, deviceID, since, until, step)
	if err != nil {
		return Series{}, err
	}
	return Series{Range: rangeKey, Step: step, Since: since, Until: until, Points: points}, nil
}

func sparkFromSeries(points []SeriesPoint) *Spark {
	sp := &Spark{CPU: []float64{}, Mem: []float64{}, Disk: []float64{}}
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
