package nws

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/gonzalop/hago/internal/components/weather"
)

// Observation holds parsed NWS observation values in HA NWS native units:
// temperatures in °C, wind speeds in km/h, pressures in Pa, visibility in m,
// humidity in %, wind direction in degrees.
type Observation struct {
	Timestamp          string
	Temperature        *float64
	Dewpoint           *float64
	WindChill          *float64
	HeatIndex          *float64
	RelativeHumidity   *float64
	WindSpeed          *float64
	WindGust           *float64
	WindDirection      *float64
	BarometricPressure *float64
	SeaLevelPressure   *float64
	Visibility         *float64
	IconTime           string
	IconWeather        []string
}

// ForecastPeriod holds one parsed NWS forecast period (hourly or twice-daily).
type ForecastPeriod struct {
	StartTime                string
	IsDaytime                bool
	TemperatureC             *float64
	DewpointC                *float64
	RelativeHumidity         *float64
	PrecipitationProbability *int64
	WindSpeedKMH             *float64
	WindBearing              *float64
	IconTime                 string
	IconWeather              []string
	ShortForecast            string
	DetailedForecast         string
}

// Client talks to api.weather.gov for a single lat/lon/station.
type Client struct {
	BaseURL string
	HTTP    *http.Client

	Lat     float64
	Lon     float64
	APIKey  string
	Station string

	mu                sync.RWMutex
	stationsURL       string
	forecastURL       string
	forecastHourlyURL string
}

// StationID returns the client's current station identifier safely.
func (c *Client) StationID() string {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.Station
}

// NewClient constructs a Client for lat/lon and apiKey.
func NewClient(lat, lon float64, apiKey string, httpClient *http.Client, baseURL string) *Client {
	if baseURL == "" {
		baseURL = defaultBaseURL
	}
	if httpClient == nil {
		httpClient = &http.Client{Timeout: 30 * time.Second}
	}
	return &Client{
		BaseURL: strings.TrimRight(baseURL, "/"),
		HTTP:    httpClient,
		Lat:     lat,
		Lon:     lon,
		APIKey:  apiKey,
	}
}

func (c *Client) userAgent() string {
	k := strings.TrimSpace(c.APIKey)
	if strings.Contains(strings.ToLower(k), "homeassistant") {
		return k
	}
	return k + " homeassistant"
}

func (c *Client) getJSON(ctx context.Context, rawURL string, out any) error {
	target := rawURL
	if strings.HasPrefix(target, "/") {
		target = c.BaseURL + target
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		return err
	}
	req.Header.Set("User-Agent", c.userAgent())
	req.Header.Set("Accept", "application/geo+json")

	resp, err := c.HTTP.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return fmt.Errorf("nws %s: HTTP %d: %s", target, resp.StatusCode, strings.TrimSpace(string(body)))
	}
	return json.NewDecoder(resp.Body).Decode(out)
}

type pointsResponse struct {
	Properties struct {
		ObservationStations string `json:"observationStations"`
		Forecast            string `json:"forecast"`
		ForecastHourly      string `json:"forecastHourly"`
	} `json:"properties"`
}

type stationsResponse struct {
	Features []struct {
		Properties struct {
			StationIdentifier string `json:"stationIdentifier"`
		} `json:"properties"`
	} `json:"features"`
}

// ResolvePoints fetches /points/{lat},{lon} to populate forecast & station URLs.
func (c *Client) ResolvePoints(ctx context.Context) error {
	path := fmt.Sprintf("/points/%.4f,%.4f", c.Lat, c.Lon)
	var pr pointsResponse
	if err := c.getJSON(ctx, path, &pr); err != nil {
		return err
	}
	c.mu.Lock()
	c.stationsURL = pr.Properties.ObservationStations
	c.forecastURL = pr.Properties.Forecast
	c.forecastHourlyURL = pr.Properties.ForecastHourly
	c.mu.Unlock()
	return nil
}

// SetStation resolves the nearest station (when station == "") or verifies
// station against the stations list for lat/lon.
func (c *Client) SetStation(ctx context.Context, station string) error {
	c.mu.RLock()
	stationsURL := c.stationsURL
	c.mu.RUnlock()
	if stationsURL == "" {
		if err := c.ResolvePoints(ctx); err != nil {
			return err
		}
		c.mu.RLock()
		stationsURL = c.stationsURL
		c.mu.RUnlock()
	}
	station = strings.ToUpper(strings.TrimSpace(station))
	if station != "" {
		c.mu.Lock()
		c.Station = station
		c.mu.Unlock()
		return nil
	}
	if stationsURL == "" {
		return fmt.Errorf("nws: no observationStations URL for %.4f,%.4f", c.Lat, c.Lon)
	}
	var sr stationsResponse
	if err := c.getJSON(ctx, stationsURL, &sr); err != nil {
		return err
	}
	for _, f := range sr.Features {
		if id := strings.TrimSpace(f.Properties.StationIdentifier); id != "" {
			c.mu.Lock()
			c.Station = id
			c.mu.Unlock()
			return nil
		}
	}
	return fmt.Errorf("nws: no observation stations found for %.4f,%.4f", c.Lat, c.Lon)
}

type quantVal struct {
	UnitCode string   `json:"unitCode"`
	Value    *float64 `json:"value"`
}

type observationsResponse struct {
	Features []struct {
		Properties struct {
			Timestamp          string   `json:"timestamp"`
			Icon               string   `json:"icon"`
			Temperature        quantVal `json:"temperature"`
			Dewpoint           quantVal `json:"dewpoint"`
			WindChill          quantVal `json:"windChill"`
			HeatIndex          quantVal `json:"heatIndex"`
			RelativeHumidity   quantVal `json:"relativeHumidity"`
			WindSpeed          quantVal `json:"windSpeed"`
			WindGust           quantVal `json:"windGust"`
			WindDirection      quantVal `json:"windDirection"`
			BarometricPressure quantVal `json:"barometricPressure"`
			SeaLevelPressure   quantVal `json:"seaLevelPressure"`
			Visibility         quantVal `json:"visibility"`
		} `json:"properties"`
	} `json:"features"`
}

// FetchObservation retrieves recent observations (last 4h) and coalesces the
// newest non-null values (matching pynws SimpleNWS.observation).
func (c *Client) FetchObservation(ctx context.Context, now time.Time) (*Observation, error) {
	station := c.StationID()
	if station == "" {
		if err := c.SetStation(ctx, ""); err != nil {
			return nil, err
		}
		station = c.StationID()
	}
	start := now.UTC().Add(-updateTimePeriod).Format(time.RFC3339)
	path := fmt.Sprintf("/stations/%s/observations?start=%s", url.PathEscape(station), url.QueryEscape(start))
	var resp observationsResponse
	if err := c.getJSON(ctx, path, &resp); err != nil {
		return nil, err
	}
	if len(resp.Features) == 0 {
		return nil, fmt.Errorf("nws: no observations returned for station %s", station)
	}
	obs := &Observation{}
	for _, f := range resp.Features {
		p := f.Properties
		if obs.Timestamp == "" && p.Timestamp != "" {
			obs.Timestamp = p.Timestamp
		}
		if obs.Temperature == nil {
			obs.Temperature = convertTempToC(p.Temperature)
		}
		if obs.Dewpoint == nil {
			obs.Dewpoint = convertTempToC(p.Dewpoint)
		}
		if obs.WindChill == nil {
			obs.WindChill = convertTempToC(p.WindChill)
		}
		if obs.HeatIndex == nil {
			obs.HeatIndex = convertTempToC(p.HeatIndex)
		}
		if obs.RelativeHumidity == nil && p.RelativeHumidity.Value != nil {
			v := *p.RelativeHumidity.Value
			obs.RelativeHumidity = &v
		}
		if obs.WindSpeed == nil {
			obs.WindSpeed = convertSpeedToKMH(p.WindSpeed)
		}
		if obs.WindGust == nil {
			obs.WindGust = convertSpeedToKMH(p.WindGust)
		}
		if obs.WindDirection == nil && p.WindDirection.Value != nil {
			v := *p.WindDirection.Value
			obs.WindDirection = &v
		}
		if obs.BarometricPressure == nil {
			obs.BarometricPressure = convertPressureToPa(p.BarometricPressure)
		}
		if obs.SeaLevelPressure == nil {
			obs.SeaLevelPressure = convertPressureToPa(p.SeaLevelPressure)
		}
		if obs.Visibility == nil {
			obs.Visibility = convertLengthToM(p.Visibility)
		}
		if len(obs.IconWeather) == 0 && p.Icon != "" {
			t, w := ParseIcon(p.Icon)
			if len(w) > 0 {
				obs.IconTime = t
				obs.IconWeather = w
			}
		}
	}
	return obs, nil
}

type forecastResponse struct {
	Properties struct {
		Periods []struct {
			StartTime           string   `json:"startTime"`
			IsDaytime           bool     `json:"isDaytime"`
			Temperature         *float64 `json:"temperature"`
			TemperatureUnit     string   `json:"temperatureUnit"`
			ProbabilityOfPrecip quantVal `json:"probabilityOfPrecipitation"`
			Dewpoint            quantVal `json:"dewpoint"`
			RelativeHumidity    quantVal `json:"relativeHumidity"`
			WindSpeed           string   `json:"windSpeed"`
			WindDirection       string   `json:"windDirection"`
			Icon                string   `json:"icon"`
			ShortForecast       string   `json:"shortForecast"`
			DetailedForecast    string   `json:"detailedForecast"`
		} `json:"periods"`
	} `json:"properties"`
}

// FetchForecast fetches either the twice-daily (hourly=false) or hourly forecast.
func (c *Client) FetchForecast(ctx context.Context, hourly bool) ([]ForecastPeriod, error) {
	c.mu.RLock()
	forecastURL := c.forecastURL
	forecastHourlyURL := c.forecastHourlyURL
	c.mu.RUnlock()
	if forecastURL == "" || forecastHourlyURL == "" {
		if err := c.ResolvePoints(ctx); err != nil {
			return nil, err
		}
		c.mu.RLock()
		forecastURL = c.forecastURL
		forecastHourlyURL = c.forecastHourlyURL
		c.mu.RUnlock()
	}
	u := forecastURL
	if hourly {
		u = forecastHourlyURL
	}
	if u == "" {
		return nil, fmt.Errorf("nws: forecast URL unavailable")
	}
	var resp forecastResponse
	if err := c.getJSON(ctx, u, &resp); err != nil {
		return nil, err
	}
	if len(resp.Properties.Periods) == 0 {
		return nil, fmt.Errorf("nws: empty forecast periods")
	}
	out := make([]ForecastPeriod, 0, len(resp.Properties.Periods))
	for _, p := range resp.Properties.Periods {
		fp := ForecastPeriod{
			StartTime:        p.StartTime,
			IsDaytime:        p.IsDaytime,
			ShortForecast:    p.ShortForecast,
			DetailedForecast: p.DetailedForecast,
		}
		if p.Temperature != nil {
			v := *p.Temperature
			if strings.EqualFold(p.TemperatureUnit, "F") {
				v = (v - 32) * 5 / 9
			}
			fp.TemperatureC = &v
		}
		fp.DewpointC = convertTempToC(p.Dewpoint)
		if p.RelativeHumidity.Value != nil {
			v := *p.RelativeHumidity.Value
			fp.RelativeHumidity = &v
		}
		if p.ProbabilityOfPrecip.Value != nil {
			v := int64(math.Round(*p.ProbabilityOfPrecip.Value))
			fp.PrecipitationProbability = &v
		}
		if ws, ok := ParseWindSpeedMPH(p.WindSpeed); ok {
			kmh := ws * 1.609344
			fp.WindSpeedKMH = &kmh
		}
		if deg, ok := compassToDegrees[strings.ToUpper(strings.TrimSpace(p.WindDirection))]; ok {
			d := deg
			fp.WindBearing = &d
		}
		if p.Icon != "" {
			fp.IconTime, fp.IconWeather = ParseIcon(p.Icon)
		}
		out = append(out, fp)
	}
	return out, nil
}

// ParseIcon extracts (day|night, weatherDescriptions) from an api.weather.gov icon URL.
// Example: "https://api.weather.gov/icons/land/day/tsra_hi,40/bkn?size=medium"
func ParseIcon(raw string) (string, []string) {
	u, err := url.Parse(raw)
	if err != nil {
		return "", nil
	}
	parts := strings.Split(strings.Trim(u.Path, "/"), "/")
	// Expected: icons/land/<day|night>/<code[,prob]>[/<code[,prob]>]
	idx := -1
	for i, seg := range parts {
		if seg == "day" || seg == "night" {
			idx = i
			break
		}
	}
	if idx < 0 || idx+1 >= len(parts) {
		return "", nil
	}
	iconTime := parts[idx]
	var weatherList []string
	for _, seg := range parts[idx+1:] {
		code := seg
		if comma := strings.IndexByte(code, ','); comma >= 0 {
			code = code[:comma]
		}
		if desc, ok := iconCodeToText[code]; ok {
			weatherList = append(weatherList, desc)
		}
	}
	return iconTime, weatherList
}

// ConvertCondition maps (iconTime, iconWeather) to an HA weather condition string.
func ConvertCondition(iconTime string, iconWeather []string) string {
	if len(iconWeather) == 0 {
		return ""
	}
	cond := iconWeather[0]
	for _, rule := range conditionRules {
		for _, w := range iconWeather {
			if slices.Contains(rule.nwsNames, w) {
				cond = rule.haCondition
				goto resolved
			}
		}
	}
resolved:
	if cond == "clear" {
		if iconTime == "day" {
			return weather.ConditionSunny
		}
		if iconTime == "night" {
			return weather.ConditionClearNight
		}
	}
	return cond
}

var numRe = regexp.MustCompile(`\d+(?:\.\d+)?`)

// ParseWindSpeedMPH parses NWS wind strings like "10 mph" or "5 to 15 mph"
// and returns the average in mph.
func ParseWindSpeedMPH(s string) (float64, bool) {
	matches := numRe.FindAllString(s, -1)
	if len(matches) == 0 {
		return 0, false
	}
	var sum float64
	var n int
	for _, m := range matches {
		if v, err := strconv.ParseFloat(m, 64); err == nil {
			sum += v
			n++
		}
	}
	if n == 0 {
		return 0, false
	}
	return sum / float64(n), true
}

func convertTempToC(q quantVal) *float64 {
	if q.Value == nil {
		return nil
	}
	v := *q.Value
	switch q.UnitCode {
	case "wmoUnit:degF":
		v = (v - 32) * 5 / 9
	case "wmoUnit:K":
		v -= 273.15
	}
	return &v
}

func convertSpeedToKMH(q quantVal) *float64 {
	if q.Value == nil {
		return nil
	}
	v := *q.Value
	switch q.UnitCode {
	case "wmoUnit:m_s-1":
		v *= 3.6
	case "wmoUnit:kn":
		v *= 1.852
	case "wmoUnit:mi_h-1":
		v *= 1.609344
	}
	return &v
}

func convertPressureToPa(q quantVal) *float64 {
	if q.Value == nil {
		return nil
	}
	v := *q.Value
	switch q.UnitCode {
	case "wmoUnit:hPa":
		v *= 100
	case "wmoUnit:kPa":
		v *= 1000
	}
	return &v
}

func convertLengthToM(q quantVal) *float64 {
	if q.Value == nil {
		return nil
	}
	v := *q.Value
	switch q.UnitCode {
	case "wmoUnit:km":
		v *= 1000
	case "wmoUnit:mi":
		v *= 1609.344
	}
	return &v
}

// distanceMeters computes great-circle distance between two lat/lon points in meters.
func distanceMeters(lat1, lon1, lat2, lon2 float64) float64 {
	const earthR = 6371000.0
	dLat := (lat2 - lat1) * math.Pi / 180
	dLon := (lon2 - lon1) * math.Pi / 180
	rLat1 := lat1 * math.Pi / 180
	rLat2 := lat2 * math.Pi / 180
	a := math.Sin(dLat/2)*math.Sin(dLat/2) +
		math.Cos(rLat1)*math.Cos(rLat2)*math.Sin(dLon/2)*math.Sin(dLon/2)
	return 2 * earthR * math.Atan2(math.Sqrt(a), math.Sqrt(1-a))
}
