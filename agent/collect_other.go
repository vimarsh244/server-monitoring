//go:build !linux

package main

import (
	"errors"
	"math"
)

type Collector struct{}

func newCollector() (*Collector, error) {
	return nil, errors.New("vitals-agent currently collects metrics on Linux only")
}

func (c *Collector) Collect() (Metrics, error) {
	return Metrics{}, errors.New("vitals-agent currently collects metrics on Linux only")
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
