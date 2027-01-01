package main

import (
	"math"
	"testing"
	"time"

	satellite "github.com/joshuaferrara/go-satellite"
)

func TestSunlit(t *testing.T) {
	at := time.Date(2026, 6, 21, 12, 0, 0, 0, time.UTC)
	ra, dec, _ := sunPosition(julianDate(at))
	sun := [3]float64{math.Cos(dec) * math.Cos(ra), math.Cos(dec) * math.Sin(ra), math.Sin(dec)}
	side := [3]float64{-math.Sin(ra), math.Cos(ra), 0} // at right angles to the sun

	// A point given by its distance towards the sun and off to the side, in km.
	point := func(toSun, off float64) satellite.Vector3 {
		return satellite.Vector3{
			X: toSun*sun[0] + off*side[0],
			Y: toSun*sun[1] + off*side[1],
			Z: toSun*sun[2] + off*side[2],
		}
	}
	tests := []struct {
		name       string
		toSun, off float64
		want       bool
	}{
		{"over the day side", 6790, 0, true},
		{"over the night side", -6790, 0, false},
		{"night side, just inside the shadow", -2330, 6370, false},
		{"night side, just outside the shadow", -2330, 6390, true},
	}
	for _, tt := range tests {
		if got := sunlit(point(tt.toSun, tt.off), at); got != tt.want {
			t.Errorf("%s: sunlit = %v, want %v", tt.name, got, tt.want)
		}
	}
}

// The expected passes were worked out separately with PyEphem 4.2.1, which has
// its own orbit model and shadow test. In the same ten days the station also
// makes passes over a dark sky while in Earth's shadow; those must not be
// listed.
func TestComputeISSPasses_OnlyVisible(t *testing.T) {
	sat := satellite.TLEToSat(
		"1 25544U 98067A   08264.51782528 -.00002182  00000-0 -11606-4 0  2927",
		"2 25544  51.6416 247.4627 0006703 130.5360 325.0288 15.72125391563537",
		satellite.GravityWGS84)
	issTLE.mu.Lock()
	prev := issTLE.sat
	issTLE.sat = &sat
	issTLE.mu.Unlock()
	t.Cleanup(func() {
		issTLE.mu.Lock()
		issTLE.sat = prev
		issTLE.mu.Unlock()
	})

	want := []struct {
		start, end string
		peakAlt    float64
	}{
		{"2008-09-21 00:24:40", "2008-09-21 00:29:40", 32.7},
		{"2008-09-22 00:52:45", "2008-09-22 00:55:30", 12.7},
		{"2008-09-22 23:42:35", "2008-09-22 23:47:45", 28.6},
		{"2008-09-24 00:10:55", "2008-09-24 00:13:05", 11.6},
	}

	start := time.Date(2008, 9, 20, 16, 0, 0, 0, time.UTC)
	got := computeISSPasses(start, 35.78, -78.64, 10*24, 100) // Raleigh, NC
	if len(got) != len(want) {
		t.Fatalf("got %d passes, want %d: %+v", len(got), len(want), got)
	}
	for i, w := range want {
		g := got[i]
		wantStart, _ := time.Parse(time.DateTime, w.start)
		wantEnd, _ := time.Parse(time.DateTime, w.end)
		if g.Start.Sub(wantStart).Abs() > 15*time.Second || g.End.Sub(wantEnd).Abs() > 15*time.Second {
			t.Errorf("pass %d: %s to %s, want about %s to %s", i,
				g.Start.Format(time.DateTime), g.End.Format(time.DateTime), w.start, w.end)
		}
		if math.Abs(g.PeakAltDeg-w.peakAlt) > 1 {
			t.Errorf("pass %d: peak %.1f°, want %.1f°", i, g.PeakAltDeg, w.peakAlt)
		}
		if g.Peak.Before(g.Start) || g.Peak.After(g.End) {
			t.Errorf("pass %d: peak %s is outside %s to %s", i, g.Peak, g.Start, g.End)
		}
	}
}
