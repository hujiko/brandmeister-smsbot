package testkit

import (
	"context"
	"errors"
	"net"
	"strings"
	"testing"
	"time"

	smsbot "github.com/hujiko/brandmeister-smsbot"
)

func TestServerErrorState(t *testing.T) {
	server := &Server{}
	if got, want := server.serverError().Error(), "testkit: local server stopped"; got != want {
		t.Fatalf("serverError() = %q, want %q", got, want)
	}

	server.setError(nil)
	if got, want := server.serverError().Error(), "testkit: local server stopped"; got != want {
		t.Fatalf("serverError() after setError(nil) = %q, want %q", got, want)
	}

	want := errors.New("first failure")
	server.setError(want)
	server.setError(errors.New("later failure"))
	if got := server.serverError(); got != want {
		t.Fatalf("serverError() = %v, want first error %v", got, want)
	}
}

func TestServerSetErrorIgnoresErrorsAfterClosing(t *testing.T) {
	server := &Server{}
	server.closing.Store(true)
	server.setError(errors.New("ignored failure"))
	if got, want := server.serverError().Error(), "testkit: local server stopped"; got != want {
		t.Fatalf("serverError() = %q, want %q", got, want)
	}
}

func TestWaitForSMS(t *testing.T) {
	want := smsbot.Message{Sender: 123, Recipient: 456, Text: "hello", Group: true}
	t.Run("queued message", func(t *testing.T) {
		server := &Server{sent: make(chan smsbot.Message, 1), done: make(chan struct{})}
		server.sent <- want

		got, err := server.WaitForSMS(context.Background())
		if err != nil {
			t.Fatalf("WaitForSMS() error = %v", err)
		}
		if got != want {
			t.Fatalf("WaitForSMS() = %#v, want %#v", got, want)
		}
	})

	t.Run("cancelled context", func(t *testing.T) {
		server := &Server{sent: make(chan smsbot.Message), done: make(chan struct{})}
		ctx, cancel := context.WithCancel(context.Background())
		cancel()

		_, err := server.WaitForSMS(ctx)
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("WaitForSMS() error = %v, want context.Canceled", err)
		}
	})

	t.Run("server stopped", func(t *testing.T) {
		server := &Server{sent: make(chan smsbot.Message), done: make(chan struct{})}
		close(server.done)

		_, err := server.WaitForSMS(context.Background())
		if got, want := err.Error(), "testkit: local server stopped"; got != want {
			t.Fatalf("WaitForSMS() error = %q, want %q", got, want)
		}
	})
}

func TestExpectSMSUsesDefaultTimeout(t *testing.T) {
	want := smsbot.Message{Sender: 123, Recipient: 456, Text: "hello"}
	server := &Server{sent: make(chan smsbot.Message, 1), done: make(chan struct{})}
	server.sent <- want

	server.ExpectSMS(t, want, 0)
}

func TestInjectSMSValidation(t *testing.T) {
	server := &Server{dmrID: 456}
	tests := []struct {
		name    string
		message smsbot.Message
		wantErr string
	}{
		{
			name:    "missing sender",
			message: smsbot.Message{Recipient: 456},
			wantErr: "testkit: SMS sender and recipient must be non-zero",
		},
		{
			name:    "missing recipient",
			message: smsbot.Message{Sender: 123},
			wantErr: "testkit: SMS sender and recipient must be non-zero",
		},
		{
			name:    "private message addressed to another ID",
			message: smsbot.Message{Sender: 123, Recipient: 789},
			wantErr: "testkit: SMS recipient 789 does not match server DMR ID 456",
		},
		{
			name:    "invalid UTF-8",
			message: smsbot.Message{Sender: 123, Recipient: 456, Text: string([]byte{0xff})},
			wantErr: "testkit: SMS text is not valid UTF-8",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := server.InjectSMS(tt.message)
			if err == nil || err.Error() != tt.wantErr {
				t.Fatalf("InjectSMS() error = %v, want %q", err, tt.wantErr)
			}
		})
	}
}

func TestWriteToBotWithoutRemoteAddress(t *testing.T) {
	server := &Server{}
	err := server.writeToBot(wirePacket{packetType: packetMessageText})
	if err == nil || err.Error() != "testkit: bot address is not available" {
		t.Fatalf("writeToBot() error = %v, want missing-address error", err)
	}
}

func TestWritePacketRejectsOversizedPayload(t *testing.T) {
	server := &Server{conn: &net.UDPConn{}}
	err := server.writePacket(&net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)}, wirePacket{
		payload: make([]byte, 1<<16),
	})
	if err == nil || err.Error() != "testkit: packet payload is too large" {
		t.Fatalf("writePacket() error = %v, want oversized-payload error", err)
	}
}

func TestEncodeDecodeMessage(t *testing.T) {
	want := smsbot.Message{Sender: 123, Recipient: 456, Text: "Grüße 👋", Group: true}
	payload, err := encodeMessage(want.Sender, want.Recipient, want.Text, want.Group)
	if err != nil {
		t.Fatalf("encodeMessage() error = %v", err)
	}
	got, err := decodeMessage(payload)
	if err != nil {
		t.Fatalf("decodeMessage() error = %v", err)
	}
	if got != want {
		t.Fatalf("decodeMessage(encodeMessage()) = %#v, want %#v", got, want)
	}
}

func TestEncodeMessageRejectsOversizedText(t *testing.T) {
	_, err := encodeMessage(1, 2, strings.Repeat("a", 1<<15), false)
	if err == nil || err.Error() != "testkit: SMS text is too large" {
		t.Fatalf("encodeMessage() error = %v, want oversized-text error", err)
	}
}

func TestDecodeMessageRejectsMalformedPayload(t *testing.T) {
	tests := []struct {
		name    string
		payload []byte
		wantErr string
	}{
		{name: "too short", payload: make([]byte, 15), wantErr: "testkit: SMS packet is too short"},
		{name: "odd text length", payload: append(make([]byte, 14), 1, 0), wantErr: "testkit: invalid SMS text length"},
		{name: "declared length mismatch", payload: append(make([]byte, 16), 0, 0), wantErr: "testkit: invalid SMS text length"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := decodeMessage(tt.payload)
			if err == nil || err.Error() != tt.wantErr {
				t.Fatalf("decodeMessage() error = %v, want %q", err, tt.wantErr)
			}
		})
	}
}

func TestEncodeDecodePacket(t *testing.T) {
	want := wirePacket{packetType: packetMessageText, payload: []byte("payload")}
	data, err := encodePacket(want)
	if err != nil {
		t.Fatalf("encodePacket() error = %v", err)
	}
	got, err := decodePacket(data)
	if err != nil {
		t.Fatalf("decodePacket() error = %v", err)
	}
	if got.packetType != want.packetType || string(got.payload) != string(want.payload) {
		t.Fatalf("decodePacket(encodePacket()) = %#v, want %#v", got, want)
	}
}

func TestEncodePacketRejectsOversizedPayload(t *testing.T) {
	_, err := encodePacket(wirePacket{payload: make([]byte, 1<<16)})
	if err == nil || err.Error() != "testkit: packet payload is too large" {
		t.Fatalf("encodePacket() error = %v, want oversized-payload error", err)
	}
}

func TestDecodePacketRejectsMalformedData(t *testing.T) {
	tests := []struct {
		name string
		data []byte
	}{
		{name: "short header", data: make([]byte, headerSize-1)},
		{name: "bad signature", data: make([]byte, headerSize)},
		{name: "payload length mismatch", data: func() []byte {
			data, _ := encodePacket(wirePacket{payload: []byte("x")})
			data[16] = 2
			return data
		}()},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if _, err := decodePacket(tt.data); err == nil {
				t.Fatal("decodePacket() succeeded, want an error")
			}
		})
	}
}

func TestDefaultTimeoutIsPositive(t *testing.T) {
	if DefaultTimeout <= 0 || DefaultTimeout < time.Second {
		t.Fatalf("DefaultTimeout = %s, want at least one second", DefaultTimeout)
	}
}

func TestNewServerAndClose(t *testing.T) {
	server := NewServer(t, 123, "password")
	if server.Address() == "" {
		t.Fatal("Address() returned an empty address")
	}
	if err := server.Close(); err != nil {
		t.Fatalf("Close() error = %v", err)
	}
}

func TestServerBotRoundTrip(t *testing.T) {
	const (
		botDMRID    = 1234567
		senderDMRID = 7654321
		talkgroup   = 91
		password    = "test-password"
	)

	server := NewServer(t, botDMRID, password)
	bot, err := smsbot.Connect(server.Address(), botDMRID, password)
	if err != nil {
		t.Fatalf("smsbot.Connect() error = %v", err)
	}
	defer bot.Close()

	outgoing := smsbot.Message{Recipient: talkgroup, Text: "outgoing", Group: true}
	if err := bot.Send(outgoing); err != nil {
		t.Fatalf("Send() error = %v", err)
	}
	wantOutgoing := outgoing
	wantOutgoing.Sender = botDMRID
	server.ExpectSMS(t, wantOutgoing, time.Second)

	incoming := smsbot.Message{Sender: senderDMRID, Recipient: talkgroup, Text: "incoming", Group: true}
	if err := server.InjectSMS(incoming); err != nil {
		t.Fatalf("InjectSMS() error = %v", err)
	}
	gotIncoming, err := bot.Receive()
	if err != nil {
		t.Fatalf("Receive() error = %v", err)
	}
	if gotIncoming != incoming {
		t.Fatalf("Receive() = %#v, want %#v", gotIncoming, incoming)
	}
}
