package main

import (
	"context"
	"math"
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

var seriesRanges = map[string]int64{
	"15m": 15 * 60,
	"1h":  60 * 60,
	"6h":  6 * 60 * 60,
	"24h": 24 * 60 * 60,
	"7d":  7 * 24 * 60 * 60,
	"30d": 30 * 24 * 60 * 60,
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
