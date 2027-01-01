package main

import (
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"io"
	"io/fs"
	"log"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
)

const (
	gastonBasePath  = "/gaston"
	gastonFullPool  = 200.0 // ft — Dominion Energy normal operating elevation

	// There is no USGS gauge on the lake. Dominion Energy, which runs the
	// dam, posts the range it expects for the day by 8 each morning.
	gastonLevelURL = "https://www.dominionenergy.com/about/lakes-and-recreation/" +
		"lake-gaston-and-roanoke-rapids-lake-nc/lake-gaston-water-levels"
	gastonLevelPollInt = 3 * time.Hour

	gastonWeatherPollInt = 30 * time.Minute

	// Persistence files (sit alongside Jordan Lake's history files on the
	// same /data/ PVC).
	gastonTempHistoryFile  = "gaston_temp_history.json"
	gastonLevelHistoryFile = "gaston_level_history.json"

	// Lake Gaston centroid for NWS grid discovery — picks up whichever
	// WFO covers it (likely AKQ/Wakefield).
	gastonPointsURL = "https://api.weather.gov/points/36.50,-77.90"
)

//go:embed gaston
var gastonFiles embed.FS

// Histories and weather data live as globals, same shape as Jordan Lake.
var (
	gastonTempHistory  = &History{}
	gastonLevelHistory = &History{}
	gastonWeather      = &WeatherData{}

	// gastonRiverGauge is on the Roanoke River at Halifax, NC, downstream of
	// the lake. Its temperature stays close to a lake surface all year. The
	// gauge at the lake's upper end, just below Kerr Dam, does not: in summer
	// it reads more than 10 °F colder.
	gastonRiverGauge = usgsGauge{
		BaseURL: usgsAPIURL,
		Station: "USGS-0208062765",
		Param:   "00010", // °C
		Convert: celsiusToFahrenheit,
		History: gastonTempHistory,
		Source:  "USGS-Gaston",
	}

	gastonForecastURL string
	gastonHourlyURL   string
)

// celsiusToFahrenheit converts a temperature reading; USGS reports water
// temperature in °C, the rest of the site shows °F.
func celsiusToFahrenheit(c float64) float64 {
	return c*9.0/5.0 + 32.0
}

// ── Expected water level ────────────────────────────────────────

var gastonLevelRowRe = regexp.MustCompile(
	`(\d{1,2}/\d{1,2}/\d{4})\D.*?(\d{3}(?:\.\d+)?)\s*(?:-|–|—|to)\s*(\d{3}(?:\.\d+)?)`)

// parseGastonLevels reads the table on Dominion's page, which has one row per
// day: the date, how the dam is being run, and the lowest and highest level
// expected, in feet above sea level. It returns the middle of each day's range.
func parseGastonLevels(page string) []DataPoint {
	var days []DataPoint
	for _, row := range strings.Split(page, "</tr>") {
		text := html.UnescapeString(marineTagRe.ReplaceAllString(row, " "))
		m := gastonLevelRowRe.FindStringSubmatch(strings.Join(strings.Fields(text), " "))
		if m == nil {
			continue
		}
		date, err := time.Parse("1/2/2006", m[1])
		if err != nil {
			continue
		}
		low, _ := strconv.ParseFloat(m[2], 64)
		high, _ := strconv.ParseFloat(m[3], 64)
		if low < 190 || high > 215 || low > high {
			continue // not a level this lake can have
		}
		days = append(days, DataPoint{
			Date:  date.Format(time.DateOnly),
			Value: math.Round((low+high)/2*100) / 100,
		})
	}
	return days
}

// gastonFetchLevel stores the level Dominion expects for today. The table also
// covers the days ahead; those are left for when they come. Yesterday's row
// will do, because the new day's is only posted in the morning.
func gastonFetchLevel(pageURL string) error {
	req, err := http.NewRequest("GET", pageURL, nil)
	if err != nil {
		return err
	}
	req.Header.Set("User-Agent", "Mozilla/5.0 (compatible; lake-level-dashboard)")
	client := &http.Client{Timeout: 30 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("fetching Dominion levels: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("Dominion returned status %d", resp.StatusCode)
	}
	page, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return fmt.Errorf("reading Dominion levels: %w", err)
	}

	now := time.Now().In(etLocation)
	today, yesterday := now.Format(time.DateOnly), now.AddDate(0, 0, -1).Format(time.DateOnly)
	var newest DataPoint
	for _, d := range parseGastonLevels(string(page)) {
		if d.Date <= today && d.Date > newest.Date {
			newest = d
		}
	}
	if newest.Date < yesterday {
		return errors.New("Dominion's page has no level for today or yesterday")
	}
	if gastonLevelHistory.SetForDate(newest.Date, newest.Value) {
		log.Printf("[Gaston] Expected water level for %s: %.2f ft", newest.Date, newest.Value)
	}
	return nil
}

func gastonLevelLoop() {
	for {
		err := gastonFetchLevel(gastonLevelURL)
		TrackAPICall("Dominion-Gaston", err)
		if err != nil {
			log.Printf("[Gaston] level refresh failed: %v", err)
		}
		time.Sleep(gastonLevelPollInt)
	}
}

// ── NWS weather ─────────────────────────────────────────────────

func gastonDiscoverNWSGrid() {
	req, _ := http.NewRequest("GET", gastonPointsURL, nil)
	req.Header.Set("User-Agent", "(lake-gaston-dashboard, contact@hipposcottomus.com)")
	client := &http.Client{Timeout: 15 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		log.Printf("[Gaston] NWS points lookup failed: %v", err)
		return
	}
	defer resp.Body.Close()
	var pts struct {
		Properties struct {
			Forecast       string `json:"forecast"`
			ForecastHourly string `json:"forecastHourly"`
		} `json:"properties"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&pts); err != nil {
		log.Printf("[Gaston] NWS points decode failed: %v", err)
		return
	}
	gastonForecastURL = pts.Properties.Forecast
	gastonHourlyURL = pts.Properties.ForecastHourly
	log.Printf("[Gaston] NWS grid discovered: forecast=%s hourly=%s", gastonForecastURL, gastonHourlyURL)
}

func updateGastonWeather() {
	if gastonForecastURL == "" || gastonHourlyURL == "" {
		gastonDiscoverNWSGrid()
		if gastonForecastURL == "" {
			log.Println("[Gaston] NWS grid not available, skipping weather update")
			return
		}
	}

	forecast, err := fetchNWSForecast(gastonForecastURL)
	TrackAPICall("NWS-Gaston", err)
	if err != nil {
		log.Printf("[Gaston] forecast error: %v", err)
	}
	hourly, errH := fetchNWSForecast(gastonHourlyURL)
	if errH != nil {
		log.Printf("[Gaston] hourly error: %v", errH)
	}

	uv, uvErr := fetchUVIndex(36.50, -77.90) // Lake Gaston centroid
	TrackAPICall("OpenMeteo-UV", uvErr)
	if uvErr != nil {
		log.Printf("[Gaston] UV index error: %v", uvErr)
	}

	gastonWeather.mu.Lock()
	defer gastonWeather.mu.Unlock()
	if forecast != nil {
		gastonWeather.Forecast = forecast
		log.Printf("[Gaston] Updated forecast: %d periods", len(forecast))
	}
	if hourly != nil {
		if len(hourly) > 24 {
			hourly = hourly[:24]
		}
		gastonWeather.Hourly = hourly
		log.Printf("[Gaston] Updated hourly forecast: %d hours", len(hourly))
	}
	if uv != nil {
		gastonWeather.UV = uv
		log.Printf("[Gaston] Updated UV index: %.1f", uv.Current)
	}
}

// ── Persistence ─────────────────────────────────────────────────

func gastonTempPath() string  { return filepath.Join(getDataDir(), gastonTempHistoryFile) }
func gastonLevelPath() string { return filepath.Join(getDataDir(), gastonLevelHistoryFile) }

func loadGastonHistories() {
	if err := gastonTempHistory.LoadFromFile(gastonTempPath()); err != nil {
		if os.IsNotExist(err) {
			log.Println("[Gaston] no persisted temp history, starting fresh")
		} else {
			log.Printf("[Gaston] failed to load temp history: %v", err)
		}
	} else {
		log.Printf("[Gaston] loaded %d days of temp history", gastonTempHistory.Len())
	}
	if err := gastonLevelHistory.LoadFromFile(gastonLevelPath()); err != nil {
		if os.IsNotExist(err) {
			log.Println("[Gaston] no persisted level history, starting fresh")
		} else {
			log.Printf("[Gaston] failed to load level history: %v", err)
		}
	} else {
		log.Printf("[Gaston] loaded %d days of level history", gastonLevelHistory.Len())
	}
}

func saveGastonHistories() {
	if err := gastonTempHistory.SaveToFile(gastonTempPath()); err != nil {
		log.Printf("[Gaston] save temp history failed: %v", err)
	}
	if err := gastonLevelHistory.SaveToFile(gastonLevelPath()); err != nil {
		log.Printf("[Gaston] save level history failed: %v", err)
	}
}

// ── Loops ───────────────────────────────────────────────────────

func gastonWeatherLoop() {
	updateGastonWeather()
	ticker := time.NewTicker(gastonWeatherPollInt)
	defer ticker.Stop()
	for range ticker.C {
		updateGastonWeather()
	}
}

// ── HTTP handlers ───────────────────────────────────────────────

type gastonCurrentResponse struct {
	Temperature *DataPoint `json:"temperature"`
	WaterLevel  *DataPoint `json:"waterLevel"`
}

func handleGastonCurrent(w http.ResponseWriter, r *http.Request) {
	resp := gastonCurrentResponse{}
	if pt, ok := gastonTempHistory.Latest(); ok {
		resp.Temperature = &pt
	}
	if pt, ok := gastonLevelHistory.Latest(); ok {
		resp.WaterLevel = &pt
	}
	writeJSON(w, resp)
}

type gastonHistoryResponse struct {
	Temperature []DataPoint `json:"temperature"`
	WaterLevel  []DataPoint `json:"waterLevel"`
}

func handleGastonHistory(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, gastonHistoryResponse{
		Temperature: gastonTempHistory.All(),
		WaterLevel:  gastonLevelHistory.All(),
	})
}

func handleGastonWeather(w http.ResponseWriter, r *http.Request) {
	gastonWeather.mu.RLock()
	defer gastonWeather.mu.RUnlock()
	writeJSON(w, struct {
		Forecast []WeatherPeriod `json:"forecast"`
		Hourly   []WeatherPeriod `json:"hourly"`
		UV       *UVData         `json:"uv,omitempty"`
	}{
		Forecast: gastonWeather.Forecast,
		Hourly:   gastonWeather.Hourly,
		UV:       gastonWeather.UV,
	})
}

// ── Init ────────────────────────────────────────────────────────

// InitGaston wires up the Lake Gaston dashboard: persistence, background
// scrapers, and HTTP routes.
func InitGaston(mux *http.ServeMux) {
	loadGastonHistories()

	go gastonLevelLoop()
	go gastonRiverGauge.run()
	go gastonWeatherLoop()
	go func() {
		ticker := time.NewTicker(1 * time.Hour)
		defer ticker.Stop()
		for range ticker.C {
			saveGastonHistories()
		}
	}()

	mux.HandleFunc(gastonBasePath+"/api/current", handleGastonCurrent)
	mux.HandleFunc(gastonBasePath+"/api/history", handleGastonHistory)
	mux.HandleFunc(gastonBasePath+"/api/weather", handleGastonWeather)

	staticSub, err := fs.Sub(gastonFiles, "gaston")
	if err != nil {
		log.Fatalf("[Gaston] failed to load embedded static files: %v", err)
	}
	fileServer := http.FileServer(http.FS(staticSub))
	mux.Handle(gastonBasePath+"/", http.StripPrefix(gastonBasePath, fileServer))

	log.Printf("[Gaston] Lake Gaston dashboard registered at %s/", gastonBasePath)
}
