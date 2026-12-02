package main

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	smsbot "github.com/hujiko/brandmeister-smsbot"
	"github.com/hujiko/brandmeister-smsbot/testkit"
)

func TestWeatherBotSMSCommands(t *testing.T) {
	const (
		botDMRID = 1234567
		senderID = 7654321
		password = "test-password"
	)

	tests := []struct {
		name         string
		incomingText string
		lookupText   string
		lookupResult string
		wantReply    string
		wantLookup   bool
	}{
		{
			name:         "help",
			incomingText: " Help ",
			wantReply:    helpText,
		},
		{
			name:         "wrong format",
			incomingText: "Berlin",
			wantReply:    "Wrong format. Send WX <City>, e.g. WX Berlin, or send help.",
		},
		{
			name:         "weather request",
			incomingText: "WX New York",
			lookupText:   "New York",
			lookupResult: "New York, USA: 18.0°C, cloudy.",
			wantReply:    "New York, USA: 18.0°C, cloudy.",
			wantLookup:   true,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			server := testkit.NewServer(t, botDMRID, password)
			bot, err := smsbot.Connect(server.Address(), botDMRID, password)
			if err != nil {
				t.Fatalf("connect bot to fake server: %v", err)
			}
			t.Cleanup(func() { _ = bot.Close() })

			lookedUp := make(chan string, 1)
			lookup := func(city string) (string, error) {
				lookedUp <- city
				return test.lookupResult, nil
			}
			finished := make(chan error, 1)
			go func() {
				finished <- runBot(bot, lookup)
			}()

			if err := server.InjectSMS(smsbot.Message{
				Sender:    senderID,
				Recipient: botDMRID,
				Text:      test.incomingText,
			}); err != nil {
				t.Fatalf("inject incoming SMS: %v", err)
			}

			server.ExpectSMS(t, smsbot.Message{
				Sender:    botDMRID,
				Recipient: senderID,
				Text:      test.wantReply,
			}, 2*time.Second)

			if test.wantLookup {
				select {
				case city := <-lookedUp:
					if city != test.lookupText {
						t.Errorf("weather lookup city = %q, want %q", city, test.lookupText)
					}
				case <-time.After(time.Second):
					t.Error("weather lookup was not called")
				}
			} else {
				select {
				case city := <-lookedUp:
					t.Errorf("weather lookup called for %q, want no lookup", city)
				default:
				}
			}

			if err := bot.Close(); err != nil {
				t.Errorf("close bot: %v", err)
			}
			select {
			case <-finished:
			case <-time.After(time.Second):
				t.Error("weather receive loop did not stop after the bot was closed")
			}
		})
	}
}

func TestWeatherRunBotReturnsAfterConnectionCloses(t *testing.T) {
	const botDMRID = 1234567
	server := testkit.NewServer(t, botDMRID, "test-password")
	bot, err := smsbot.Connect(server.Address(), botDMRID, "test-password")
	if err != nil {
		t.Fatalf("connect bot to fake server: %v", err)
	}
	if err := bot.Close(); err != nil {
		t.Fatalf("close bot before starting loop: %v", err)
	}

	err = runBot(bot, func(string) (string, error) {
		t.Fatal("weather lookup called without an incoming message")
		return "", nil
	})
	if err == nil || !strings.HasPrefix(err.Error(), "receive SMS:") {
		t.Fatalf("runBot() error = %v, want receive error", err)
	}
}

func TestCurrentWeatherUsesGeocodingAndForecastAPIs(t *testing.T) {
	previousGeocodingEndpoint := geocodingEndpoint
	previousForecastEndpoint := forecastEndpoint
	previousHTTPClient := weatherHTTPClient
	t.Cleanup(func() {
		geocodingEndpoint = previousGeocodingEndpoint
		forecastEndpoint = previousForecastEndpoint
		weatherHTTPClient = previousHTTPClient
	})

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/geocoding":
			if got := r.URL.Query().Get("name"); got != "New York" {
				t.Errorf("geocoding name = %q, want %q", got, "New York")
			}
			_, _ = w.Write([]byte(`{"results":[{"name":"New York","country":"United States","latitude":40.7,"longitude":-74.0}]}`))
		case "/forecast":
			if got := r.URL.Query().Get("current"); got != "temperature_2m,wind_speed_10m,weather_code" {
				t.Errorf("requested current variables = %q", got)
			}
			_, _ = w.Write([]byte(`{"current":{"temperature_2m":18.4,"wind_speed_10m":10.2,"weather_code":3}}`))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(server.Close)

	geocodingEndpoint = server.URL + "/geocoding"
	forecastEndpoint = server.URL + "/forecast"
	weatherHTTPClient = server.Client()

	got, err := currentWeather("New York")
	if err != nil {
		t.Fatalf("currentWeather() error = %v", err)
	}
	want := "New York, United States: 18.4°C, overcast, wind 10 km/h. Sources: https://open-meteo.com/ https://www.geonames.org/"
	if got != want {
		t.Fatalf("currentWeather() = %q, want %q", got, want)
	}
}

func TestCurrentWeatherReportsUnknownCity(t *testing.T) {
	previousGeocodingEndpoint := geocodingEndpoint
	previousForecastEndpoint := forecastEndpoint
	previousHTTPClient := weatherHTTPClient
	t.Cleanup(func() {
		geocodingEndpoint = previousGeocodingEndpoint
		forecastEndpoint = previousForecastEndpoint
		weatherHTTPClient = previousHTTPClient
	})

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/geocoding" {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write([]byte(`{"results":[]}`))
	}))
	t.Cleanup(server.Close)
	geocodingEndpoint = server.URL + "/geocoding"
	forecastEndpoint = server.URL + "/forecast"
	weatherHTTPClient = server.Client()

	_, err := currentWeather("Nowhere")
	if !errors.Is(err, errCityNotFound) {
		t.Fatalf("currentWeather() error = %v, want errCityNotFound", err)
	}
}
