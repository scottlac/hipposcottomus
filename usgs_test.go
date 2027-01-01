package main

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// testGauge returns a gauge that gets reply from every request, and the last
// request it made.
func testGauge(t *testing.T, reply string) (usgsGauge, *http.Request) {
	t.Helper()
	last := &http.Request{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		*last = *r
		fmt.Fprint(w, reply)
	}))
	t.Cleanup(srv.Close)
	return usgsGauge{BaseURL: srv.URL, Station: "USGS-02098197", Param: "00062", History: &History{}}, last
}

func usgsReply(features ...string) string {
	return `{"type":"FeatureCollection","features":[` + strings.Join(features, ",") + `]}`
}

func usgsFeature(at string, value string) string {
	return fmt.Sprintf(`{"type":"Feature","properties":{"time":%q,"value":%s},"geometry":null}`, at, value)
}

func TestUSGSGauge_Daily(t *testing.T) {
	g, last := testGauge(t, usgsReply( // in no particular order, as USGS sends them
		usgsFeature("2026-12-31", `"217.14"`),
		usgsFeature("2026-12-29", `"218.37"`),
		usgsFeature("2026-12-30", `null`), // sensor out
	))
	g.History.SetForDate("2026-12-29", 218.46) // the Corps report's reading

	if err := g.refreshDaily(30); err != nil {
		t.Fatal(err)
	}
	want := []DataPoint{{"2026-12-29", 218.37}, {"2026-12-31", 217.14}}
	if got := g.History.All(); fmt.Sprint(got) != fmt.Sprint(want) {
		t.Errorf("history = %v, want %v", got, want)
	}
	q := last.URL.Query()
	if last.URL.Path != "/daily/items" || q.Get("monitoring_location_id") != "USGS-02098197" ||
		q.Get("parameter_code") != "00062" || q.Get("statistic_id") != "00003" {
		t.Errorf("asked for %s", last.URL)
	}
}

func TestUSGSGauge_LatestReplacesTodaysValue(t *testing.T) {
	now := time.Now()
	g, _ := testGauge(t, usgsReply(
		usgsFeature("2019-06-01T12:00:00+00:00", `"1.5"`), // a sensor since removed
		usgsFeature(now.UTC().Format(time.RFC3339), `"10"`),
	))
	g.Convert = celsiusToFahrenheit
	today := now.In(etLocation).Format(time.DateOnly)
	g.History.SetForDate(today, 40)

	if err := g.refreshLatest(); err != nil {
		t.Fatal(err)
	}
	if got := g.History.All(); len(got) != 1 || got[0] != (DataPoint{today, 50}) {
		t.Errorf("history = %v, want 50 on %s only", got, today)
	}
}

// A gauge that stops sending keeps offering its last reading. That must not
// pass for today's, nor replace the average of the day it came from.
func TestUSGSGauge_QuietGauge(t *testing.T) {
	stopped := time.Now().AddDate(0, 0, -3)
	g, _ := testGauge(t, usgsReply(usgsFeature(stopped.UTC().Format(time.RFC3339), `"219.9"`)))
	day := stopped.In(etLocation).Format(time.DateOnly)
	g.History.SetForDate(day, 217.5)

	if err := g.refreshLatest(); err == nil {
		t.Error("a three-day-old reading should be reported as an error")
	}
	if got := g.History.All(); len(got) != 1 || got[0] != (DataPoint{day, 217.5}) {
		t.Errorf("history = %v, want the day's average kept", got)
	}
}

// USGS answers 200 with an empty list for a station that has no such data.
// Lake Gaston's old station did that for months and counted as healthy.
func TestUSGSGauge_EmptyReplyIsAnError(t *testing.T) {
	for _, reply := range []string{usgsReply(), usgsReply(usgsFeature("2026-12-31", `null`))} {
		g, _ := testGauge(t, reply)
		if err := g.refreshDaily(30); err == nil {
			t.Errorf("refreshDaily(%s) returned no error", reply)
		}
		if err := g.refreshLatest(); err == nil {
			t.Errorf("refreshLatest(%s) returned no error", reply)
		}
	}
}
