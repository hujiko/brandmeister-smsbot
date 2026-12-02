package smsbot_test

import (
	"errors"
	"strings"
	"testing"

	smsbot "github.com/hujiko/brandmeister-smsbot"
	"github.com/hujiko/brandmeister-smsbot/testkit"
)

func TestConnectReturnsNonRetryableErrorsForInvalidConfiguration(t *testing.T) {
	tests := []struct {
		name       string
		server     string
		dmrID      uint32
		password   string
		wantDetail string
	}{
		{
			name:       "zero DMR ID",
			server:     "master.example.net",
			dmrID:      0,
			password:   "test-password",
			wantDetail: "DMR ID must be non-zero",
		},
		{
			name:       "empty password",
			server:     "master.example.net",
			dmrID:      1234567,
			password:   "",
			wantDetail: "BrandMeister password must not be empty",
		},
		{
			name:       "empty server",
			server:     "",
			dmrID:      1234567,
			password:   "test-password",
			wantDetail: "server address must not be empty",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			bot, err := smsbot.Connect(tt.server, tt.dmrID, tt.password)
			if bot != nil {
				t.Fatal("Connect() bot != nil, want nil")
			}
			if err == nil {
				t.Fatal("Connect() error = nil, want validation error")
			}

			var botErr *smsbot.Error
			if !errors.As(err, &botErr) {
				t.Fatalf("Connect() error type = %T, want *smsbot.Error", err)
			}
			if botErr.Operation != "connect" {
				t.Errorf("Operation = %q, want connect", botErr.Operation)
			}
			if botErr.Retryable {
				t.Error("Connect() error is retryable, want false")
			}
			if !strings.Contains(err.Error(), tt.wantDetail) {
				t.Errorf("Connect() error = %q, want it to contain %q", err, tt.wantDetail)
			}
		})
	}
}

func TestConnectAndClose(t *testing.T) {
	const (
		botDMRID = 1234567
		password = "test-password"
	)

	server := testkit.NewServer(t, botDMRID, password)
	bot, err := smsbot.Connect(server.Address(), botDMRID, password)
	if err != nil {
		t.Fatalf("Connect() error = %v", err)
	}
	if bot == nil {
		t.Fatal("Connect() bot = nil, want a connected bot")
	}
	if err := bot.Close(); err != nil {
		t.Fatalf("Close() error = %v", err)
	}
}
