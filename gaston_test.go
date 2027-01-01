package main

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

// dominionPage is the level table as Dominion's site sends it, with one row
// for each given day.
func dominionPage(days ...time.Time) string {
	page := `<h1>Lake Gaston Water Levels</h1><p>Updated 8/1/2026 - 250 words</p>
<table class="table"><thead><tr><th>Day</th><th>Date</th><th>Mode of Operation</th>
<th>Anticipated Levels (feet above msl)</th></tr></thead><tbody>`
	for i, d := range days {
		page += fmt.Sprintf(`
        <tr>
            <td>%s&nbsp;</td>
            <td>%s&nbsp;</td>
            <td>Drought Operation</td>
            <td>%.2f - %.2f&nbsp;</td>
        </tr>`, d.Weekday(), d.Format("1/2/2006"), 199.72+float64(i), 199.89+float64(i))
	}
	return page + "</tbody></table>"
}

func TestParseGastonLevels(t *testing.T) {
	jan1 := time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)
	got := parseGastonLevels(dominionPage(jan1, jan1.AddDate(0, 0, 1)))
	want := []DataPoint{{"2027-01-01", 199.81}, {"2027-01-02", 200.81}}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Errorf("parseGastonLevels = %v, want %v", got, want)
	}
	if got := parseGastonLevels("<tr><td>1/1/2027</td><td>999.00 - 999.50</td></tr>"); len(got) != 0 {
		t.Errorf("an impossible level was accepted: %v", got)
	}
}

func TestGastonFetchLevel(t *testing.T) {
	now := time.Now().In(etLocation)
	day := func(offset int) time.Time { return now.AddDate(0, 0, offset) }
	date := func(offset int) string { return day(offset).Format(time.DateOnly) }

	for _, tc := range []struct {
		name string
		page string
		want []DataPoint // empty: an error
	}{
		{"today and the days ahead", dominionPage(day(0), day(1), day(2)), []DataPoint{{date(0), 199.81}}},
		{"today's not posted yet", dominionPage(day(-1)), []DataPoint{{date(-1), 199.81}}},
		{"page no longer updated", dominionPage(day(-5), day(-4)), nil},
		{"table gone", "<h1>Lake Gaston Water Levels</h1>", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			saved := gastonLevelHistory
			gastonLevelHistory = &History{}
			t.Cleanup(func() { gastonLevelHistory = saved })
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				fmt.Fprint(w, tc.page)
			}))
			defer srv.Close()

			err := gastonFetchLevel(srv.URL)
			if (err != nil) != (tc.want == nil) {
				t.Errorf("error = %v", err)
			}
			if got := gastonLevelHistory.All(); fmt.Sprint(got) != fmt.Sprint(tc.want) {
				t.Errorf("history = %v, want %v", got, tc.want)
			}
		})
	}
}
