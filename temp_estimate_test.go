package main

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

// openMeteoStub serves n days of highs and lows from start. Days for which
// blank returns true come back as null, as Open-Meteo sends them when it has
// no value.
func openMeteoStub(t *testing.T, start string, n int, hi, lo float64, blank func(i int) bool) string {
	t.Helper()
	first, err := time.Parse(time.DateOnly, start)
	if err != nil {
		t.Fatal(err)
	}
	var days, his, los string
	for i := 0; i < n; i++ {
		sep := ","
		if i == 0 {
			sep = ""
		}
		h, l := fmt.Sprint(hi), fmt.Sprint(lo)
		if blank(i) {
			h, l = "null", "null"
		}
		days += sep + `"` + first.AddDate(0, 0, i).Format(time.DateOnly) + `"`
		his += sep + h
		los += sep + l
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, `{"daily":{"time":[%s],"temperature_2m_max":[%s],"temperature_2m_min":[%s]}}`, days, his, los)
	}))
	t.Cleanup(srv.Close)
	return srv.URL
}

func fetchStub(t *testing.T, url string) []dailyAirTemp {
	t.Helper()
	daily, err := fetchOpenMeteoDaily(url, "past_days=1", 28.5, -81.5)
	if err != nil {
		t.Fatal(err)
	}
	return daily
}

// What happened to Lake Minneola and Lake Conway in spring 2026: the recent
// feed had no values for its older days, they were read as 0°F, and they
// replaced good values from the archive.
func TestTempEstimate_BlankDaysDoNotBecomeZero(t *testing.T) {
	archive := fetchStub(t, openMeteoStub(t, "2026-02-20", 60, 80, 60, func(int) bool { return false }))
	recent := fetchStub(t, openMeteoStub(t, "2026-03-02", 92, 82, 62, func(i int) bool { return i < 30 }))

	h := &History{}
	h.AddWithDate("2026-03-15", 0) // stored by the old version

	storeTempEstimates(h, mergeDailyByDate(archive, recent), 7)

	points := h.All()
	if want := 102 - 6; len(points) != want { // Feb 20 to Jun 1, less the first partial window
		t.Errorf("got %d days, want %d", len(points), want)
	}
	for _, p := range points {
		if p.Value < 70 || p.Value > 72 {
			t.Errorf("%s: estimate %.1f°F, want 70 to 72", p.Date, p.Value)
		}
	}
}

func TestTempEstimate_NeedsDaysInARow(t *testing.T) {
	// Ten days with the fifth one missing: no 7 days in a row.
	daily := fetchStub(t, openMeteoStub(t, "2026-05-01", 10, 80, 60, func(i int) bool { return i == 4 }))
	if len(daily) != 9 {
		t.Fatalf("got %d days, want 9", len(daily))
	}
	h := &History{}
	if n := storeTempEstimates(h, daily, 7); n != 0 || h.Len() != 0 {
		t.Errorf("stored %d estimates across a gap: %+v", n, h.All())
	}
	if n := storeTempEstimates(h, daily[4:], 5); n != 1 {
		t.Errorf("stored %d estimates from five days in a row, want 1", n)
	}
}
