package main

import (
	"strings"
	"testing"
	"time"

	smsbot "github.com/hujiko/brandmeister-smsbot"
	"github.com/hujiko/brandmeister-smsbot/testkit"
)

func TestParrotRepliesWithTheSameMessage(t *testing.T) {
	const (
		botDMRID = 1234567
		senderID = 7654321
		password = "test-password"
	)

	// Start a local protocol-compatible server. It authenticates the bot and
	// records any SMS the bot sends, so this test never contacts BrandMeister.
	server := testkit.NewServer(t, botDMRID, password)
	bot, err := smsbot.Connect(server.Address(), botDMRID, password)
	if err != nil {
		t.Fatalf("connect bot to fake server: %v", err)
	}

	// Run the example's real receive-and-reply loop in the background. The test
	// will stop it after observing the reply by closing the bot connection.
	finished := make(chan error, 1)
	go func() {
		finished <- runBot(bot)
	}()

	incoming := smsbot.Message{
		Sender:    senderID,
		Recipient: botDMRID,
		Text:      "Hello, parrot!",
	}
	if err := server.InjectSMS(incoming); err != nil {
		t.Fatalf("inject incoming SMS: %v", err)
	}

	// ExpectSMS fails if no response arrives within the timeout, and it compares
	// sender, recipient, and text so the test checks the complete reply.
	server.ExpectSMS(t, smsbot.Message{
		Sender:    botDMRID,
		Recipient: senderID,
		Text:      incoming.Text,
	}, 2*time.Second)

	if err := bot.Close(); err != nil {
		t.Fatalf("close bot: %v", err)
	}
	select {
	case <-finished:
	case <-time.After(time.Second):
		t.Fatal("parrot receive loop did not stop after the bot was closed")
	}
}

func TestParrotRepliesToTheSameTalkgroup(t *testing.T) {
	const (
		botDMRID    = 1234567
		senderID    = 7654321
		talkgroupID = 91
		password    = "test-password"
	)

	server := testkit.NewServer(t, botDMRID, password)
	bot, err := smsbot.Connect(server.Address(), botDMRID, password)
	if err != nil {
		t.Fatalf("connect bot to fake server: %v", err)
	}

	finished := make(chan error, 1)
	go func() {
		finished <- runBot(bot)
	}()

	incoming := smsbot.Message{
		Sender:    senderID,
		Recipient: talkgroupID,
		Text:      "Hello, group!",
		Group:     true,
	}
	if err := server.InjectSMS(incoming); err != nil {
		t.Fatalf("inject incoming group SMS: %v", err)
	}

	server.ExpectSMS(t, smsbot.Message{
		Sender:    botDMRID,
		Recipient: talkgroupID,
		Text:      incoming.Text,
		Group:     true,
	}, 2*time.Second)

	if err := bot.Close(); err != nil {
		t.Fatalf("close bot: %v", err)
	}
	select {
	case <-finished:
	case <-time.After(time.Second):
		t.Fatal("parrot receive loop did not stop after the bot was closed")
	}
}

func TestParrotRunBotReturnsAfterConnectionCloses(t *testing.T) {
	const botDMRID = 1234567
	server := testkit.NewServer(t, botDMRID, "test-password")
	bot, err := smsbot.Connect(server.Address(), botDMRID, "test-password")
	if err != nil {
		t.Fatalf("connect bot to fake server: %v", err)
	}
	if err := bot.Close(); err != nil {
		t.Fatalf("close bot before starting loop: %v", err)
	}

	err = runBot(bot)
	if err == nil || !strings.Contains(err.Error(), "receive SMS:") {
		t.Fatalf("runBot() error = %v, want receive error", err)
	}
}
