package main

import (
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"
)

// USGS Water Data API. It replaces the WaterServices API this site used to
// call, which USGS shuts down on February 22, 2027.
const (
	usgsAPIURL       = "https://api.waterdata.usgs.gov/ogcapi/v1/collections"
	usgsPollInterval = 15 * time.Minute
	usgsDailyRefresh = 6 * time.Hour
	usgsHistoryDays  = 5 * 365
	usgsRecentDays   = 30
)

// usgsGauge is one quantity measured at one USGS station, and the history its
// readings are kept in.
type usgsGauge struct {
	BaseURL string                // usgsAPIURL, except in tests
	Station string                // "USGS-02098197"
	Param   string                // parameter code, e.g. "00062" for reservoir level
	Convert func(float64) float64 // to the unit shown on the site; nil if it already is
	History *History
	Source  string // name on the API-health page and in the log
}

type usgsReading struct {
	Time  string // "2026-12-31" for a daily average, RFC 3339 for a single reading
	Value float64
}

// fetch reads from one of the API's collections. An empty answer is an error.
// Otherwise a station that has nothing to report would look healthy for good.
func (g usgsGauge) fetch(collection string, extra url.Values) ([]usgsReading, error) {
	q := url.Values{
		"f":                      {"json"},
		"monitoring_location_id": {g.Station},
		"parameter_code":         {g.Param},
		"properties":             {"time,value"},
		"skipGeometry":           {"true"},
	}
	for k, v := range extra {
		q[k] = v
	}
	client := &http.Client{Timeout: 30 * time.Second}
	resp, err := client.Get(g.BaseURL + "/" + collection + "/items?" + q.Encode())
	if err != nil {
		return nil, fmt.Errorf("fetching USGS %s: %w", collection, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("USGS %s returned status %d", collection, resp.StatusCode)
	}

	var body struct {
		Features []struct {
			Properties struct {
				Time  string  `json:"time"`
				Value *string `json:"value"` // null while a sensor is out, e.g. iced over
			} `json:"properties"`
		} `json:"features"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
		return nil, fmt.Errorf("decoding USGS %s: %w", collection, err)
	}

	var readings []usgsReading
	for _, f := range body.Features {
		if f.Properties.Value == nil {
			continue
		}
		v, err := strconv.ParseFloat(*f.Properties.Value, 64)
		if err != nil {
			continue
		}
		if g.Convert != nil {
			v = g.Convert(v)
		}
		readings = append(readings, usgsReading{Time: f.Properties.Time, Value: v})
	}
	if len(readings) == 0 {
		return nil, fmt.Errorf("USGS %s has no readings for %s", collection, g.Station)
	}
	return readings, nil
}

// refreshDaily stores the average of each of the last days days. USGS works a
// day's average out overnight.
func (g usgsGauge) refreshDaily(days int) error {
	now := time.Now().In(etLocation)
	daily, err := g.fetch("daily", url.Values{
		"statistic_id": {"00003"}, // mean
		"time":         {now.AddDate(0, 0, -days).Format(time.DateOnly) + "/" + now.Format(time.DateOnly)},
		"limit":        {"5000"}, // above usgsHistoryDays, so everything fits on one page
	})
	if err != nil {
		return err
	}
	for _, r := range daily {
		if _, err := time.Parse(time.DateOnly, r.Time); err == nil {
			g.History.SetForDate(r.Time, r.Value)
		}
	}
	log.Printf("[%s] Stored %d daily averages", g.Source, len(daily))
	return nil
}

// refreshLatest stores the newest single reading as today's value, until the
// day's average is available. Returns an error if the gauge has gone quiet.
func (g usgsGauge) refreshLatest() error {
	latest, err := g.fetch("latest-continuous", nil)
	if err != nil {
		return err
	}
	// A station with more than one sensor gives a reading from each.
	newest := slices.MaxFunc(latest, func(a, b usgsReading) int { return strings.Compare(a.Time, b.Time) })
	at, err := time.Parse(time.RFC3339, newest.Time)
	if err != nil {
		return fmt.Errorf("USGS reading has an unknown time: %w", err)
	}
	at = at.In(etLocation)
	date := at.Format(time.DateOnly)
	if date == time.Now().In(etLocation).Format(time.DateOnly) {
		g.History.SetForDate(date, newest.Value)
	} else {
		// From an earlier day, which may already have its average.
		g.History.AddWithDate(date, newest.Value)
	}
	if time.Since(at) > 24*time.Hour {
		return fmt.Errorf("newest USGS reading is from %s", at.Format("Jan 2, 2006, 3:04 PM"))
	}
	return nil
}

// run keeps the history up to date for as long as the site is up. It never
// holds up startup: until the first answer arrives, the site shows what was
// saved on disk.
func (g usgsGauge) run() {
	track := func(err error) bool {
		TrackAPICall(g.Source, err)
		if err != nil {
			log.Printf("[%s] %v", g.Source, err)
		}
		return err == nil
	}

	days := usgsHistoryDays
	var lastDaily time.Time
	for {
		if time.Since(lastDaily) >= usgsDailyRefresh && track(g.refreshDaily(days)) {
			lastDaily = time.Now()
			days = usgsRecentDays
		}
		track(g.refreshLatest())
		time.Sleep(usgsPollInterval)
	}
}
