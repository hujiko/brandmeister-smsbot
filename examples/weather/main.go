// Package main contains an SMS weather bot. Send it "WX Berlin" to get current
// weather for Berlin, or send "help" to see the command format.
package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"strings"
	"time"

	smsbot "github.com/hujiko/brandmeister-smsbot"
)

// Set these constants to the server and credentials for the BrandMeister
// account that will run this bot. The password belongs to the hotspot account.
const (
	master   = "master.example.net:54006"
	dmrID    = uint32(1234567)
	password = "replace-with-your-hotspot-password"
)

// weatherHTTPClient gives the external weather service a limited amount of
// time to respond. Without a timeout, a stalled network request could stop the
// bot from receiving any more SMS messages indefinitely.
var weatherHTTPClient = &http.Client{Timeout: 10 * time.Second}

// These endpoint variables make the weather service replaceable by an
// httptest server in tests while keeping the production URLs as defaults.
var (
	geocodingEndpoint = "https://geocoding-api.open-meteo.com/v1/search"
	forecastEndpoint  = "https://api.open-meteo.com/v1/forecast"
)

const helpText = "Weather help: send WX <City> for current weather, e.g. WX Berlin. Send help to see this message again."

// errCityNotFound distinguishes an unknown city from a temporary weather API
// problem so the bot can give the sender a useful response.
var errCityNotFound = errors.New("city not found")

func main() {
	// run returns when the bot cannot connect or a permanent connection problem
	// occurs. log.Fatal prints the reason before stopping the program.
	if err := run(); err != nil {
		log.Fatal(err)
	}
}

func run() error {
	// Connect establishes the authenticated SMS connection using the constants
	// above. The returned bot handles the network protocol for this example.
	bot, err := smsbot.Connect(master, dmrID, password)
	if err != nil {
		return fmt.Errorf("connect to BrandMeister: %w", err)
	}
	// Close the connection whenever run returns, including when a later
	// receive or send operation fails.
	return runBot(bot, currentWeather)
}

// weatherLookup is the function the message loop uses to look up a city's
// current weather. Passing it in lets the example be tested without relying on
// a live external weather service.
type weatherLookup func(city string) (string, error)

// runBot contains the message-processing loop separately from connection
// setup, so tests can run the exact SMS behavior with a local fake server.
func runBot(bot *smsbot.Bot, lookup weatherLookup) error {
	defer bot.Close()
	log.Printf("weather bot connected as DMR ID %d", dmrID)
	for {
		// Receive waits until BrandMeister delivers an SMS or reports a problem.
		message, err := bot.Receive()
		if err != nil {
			// Retryable errors are temporary reports from the service. Logging
			// them and continuing lets the bot remain available for later SMS.
			if smsbot.IsRetryable(err) {
				log.Printf("temporary SMS receive problem: %v", err)
				continue
			}
			return fmt.Errorf("receive SMS: %w", err)
		}

		log.Printf("SMS from DMR ID %d: %q", message.Sender, message.Text)

		// DraftReply addresses private messages back to their sender and group
		// messages back to the same talkgroup. The text is filled in below.
		reply := message.DraftReply("")
		request := strings.TrimSpace(message.Text)

		// Help is a complete command by itself. Compare case-insensitively so
		// "help", "HELP", and " Help " all work the same way.
		if strings.EqualFold(request, "help") {
			reply.Text = helpText
		} else {
			// parseWeatherRequest accepts a command beginning with WX followed
			// by a city name. If the sender used another format, explain the
			// expected syntax instead of making a weather request.
			city, parseErr := parseWeatherRequest(request)
			if parseErr != nil {
				log.Printf("invalid weather request from DMR ID %d: %q", message.Sender, message.Text)
				reply.Text = "Wrong format. Send WX <City>, e.g. WX Berlin, or send help."
			} else {
				// Look up the city first, then ask for the current weather at its
				// coordinates. Errors are returned as a short SMS-friendly reply;
				// their detail is also written to the bot's log for the operator.
				weather, weatherErr := lookup(city)
				if weatherErr != nil {
					log.Printf("weather lookup for %q failed: %v", city, weatherErr)
					if errors.Is(weatherErr, errCityNotFound) {
						reply.Text = fmt.Sprintf("I couldn't find the city %q. Check its spelling and try again.", city)
					} else {
						reply.Text = fmt.Sprintf("Sorry, I couldn't get current weather for %s right now. Please try again later.", city)
					}
				} else {
					reply.Text = weather
				}
			}
		}

		// Send transmits the answer to the original sender. A send failure is
		// returned so the operator can see why the bot stopped responding.
		if err := bot.Send(reply); err != nil {
			return fmt.Errorf("send reply to DMR ID %d: %w", reply.Recipient, err)
		}
	}
}

// parseWeatherRequest checks the command and returns its city. Keeping this
// parsing separate from the network work makes the accepted text format easy
// to see and adjust. City names can contain spaces, as in "WX New York".
func parseWeatherRequest(text string) (string, error) {
	trimmed := strings.TrimSpace(text)
	commandEnd := strings.IndexAny(trimmed, " \t\r\n")
	if commandEnd < 0 {
		return "", errors.New("expected WX followed by a city name")
	}
	command := trimmed[:commandEnd]
	city := strings.TrimSpace(trimmed[commandEnd:])
	if !strings.EqualFold(command, "WX") || city == "" {
		return "", errors.New("expected WX followed by a city name")
	}
	return city, nil
}

// location is the small part of an Open-Meteo geocoding result that this
// example needs: a display name and coordinates for the forecast request.
type location struct {
	Name      string  `json:"name"`
	Country   string  `json:"country"`
	Latitude  float64 `json:"latitude"`
	Longitude float64 `json:"longitude"`
}

// currentResponse contains just the current values requested from the
// forecast endpoint. The JSON tags connect Go field names to API field names.
type currentResponse struct {
	Current struct {
		Temperature float64 `json:"temperature_2m"`
		WindSpeed   float64 `json:"wind_speed_10m"`
		WeatherCode int     `json:"weather_code"`
	} `json:"current"`
}

// currentWeather resolves a city name to coordinates and fetches its current
// temperature, wind speed, and weather description from Open-Meteo.
func currentWeather(city string) (string, error) {
	// The Geocoding API turns a human-readable city name into latitude and
	// longitude, which are required by the weather forecast endpoint.
	geocodingQuery := url.Values{}
	geocodingQuery.Set("name", city)
	geocodingQuery.Set("count", "1")
	geocodingQuery.Set("language", "en")
	geocodingQuery.Set("format", "json")
	var geocodingResponse struct {
		Results []location `json:"results"`
	}
	if err := getJSON(geocodingEndpoint, geocodingQuery, &geocodingResponse); err != nil {
		return "", fmt.Errorf("search for city: %w", err)
	}
	if len(geocodingResponse.Results) == 0 {
		return "", errCityNotFound
	}
	place := geocodingResponse.Results[0]

	// The Forecast API provides current weather variables when a location's
	// coordinates and a comma-separated current variable list are supplied.
	forecastQuery := url.Values{}
	forecastQuery.Set("latitude", fmt.Sprintf("%f", place.Latitude))
	forecastQuery.Set("longitude", fmt.Sprintf("%f", place.Longitude))
	forecastQuery.Set("current", "temperature_2m,wind_speed_10m,weather_code")
	forecastQuery.Set("temperature_unit", "celsius")
	forecastQuery.Set("wind_speed_unit", "kmh")
	forecastQuery.Set("timezone", "auto")
	var forecast currentResponse
	if err := getJSON(forecastEndpoint, forecastQuery, &forecast); err != nil {
		return "", fmt.Errorf("request current weather: %w", err)
	}

	// Include country when the geocoder returned it, helping distinguish
	// places that share a city name while keeping the SMS response short.
	displayName := place.Name
	if place.Country != "" {
		displayName += ", " + place.Country
	}
	return fmt.Sprintf("%s: %.1f°C, %s, wind %.0f km/h. Sources: https://open-meteo.com/ https://www.geonames.org/",
		displayName,
		forecast.Current.Temperature,
		weatherDescription(forecast.Current.WeatherCode),
		forecast.Current.WindSpeed,
	), nil
}

// getJSON sends a GET request with query parameters and decodes its JSON
// response into destination. It centralizes HTTP status and decoding errors
// for both Open-Meteo API calls.
func getJSON(endpoint string, query url.Values, destination any) error {
	requestURL := endpoint + "?" + query.Encode()
	response, err := weatherHTTPClient.Get(requestURL)
	if err != nil {
		return fmt.Errorf("HTTP request failed: %w", err)
	}
	defer response.Body.Close()

	if response.StatusCode < http.StatusOK || response.StatusCode >= http.StatusMultipleChoices {
		return fmt.Errorf("weather service returned HTTP %s", response.Status)
	}
	if err := json.NewDecoder(io.LimitReader(response.Body, 1<<20)).Decode(destination); err != nil {
		return fmt.Errorf("decode weather service response: %w", err)
	}
	return nil
}

// weatherDescription translates the WMO weather codes returned by Open-Meteo
// into short words that are easier to understand in an SMS message.
func weatherDescription(code int) string {
	switch code {
	case 0:
		return "clear sky"
	case 1:
		return "mostly clear"
	case 2:
		return "partly cloudy"
	case 3:
		return "overcast"
	case 45, 48:
		return "fog"
	case 51, 53, 55:
		return "drizzle"
	case 56, 57:
		return "freezing drizzle"
	case 61, 63, 65:
		return "rain"
	case 66, 67:
		return "freezing rain"
	case 71, 73, 75, 77:
		return "snow"
	case 80, 81, 82:
		return "rain showers"
	case 85, 86:
		return "snow showers"
	case 95, 96, 99:
		return "thunderstorm"
	default:
		return "unknown conditions"
	}
}
