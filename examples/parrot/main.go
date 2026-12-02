// Package main contains a small SMS bot that repeats each received message
// back to the person or talkgroup that sent it. It is intended as a starting
// point for building your own BrandMeister SMS bot.
package main

import (
	"fmt"
	"log"

	smsbot "github.com/hujiko/brandmeister-smsbot"
)

// These constants hold the connection details for this example. Replace the
// sample values with the details for your own BrandMeister hotspot and account
// before running the program. The server may be a hostname by itself, or a
// hostname followed by the ODMRTP port, such as "master.example.net:54006".
const (
	master   = "master.example.net:54006"
	dmrID    = uint32(1234567)
	password = "replace-with-your-hotspot-password"
)

func main() {
	// run returns an error when the bot cannot connect or a non-retryable
	// problem prevents it from continuing. log.Fatal prints that error and
	// exits the program with a non-zero status.
	if err := run(); err != nil {
		log.Fatal(err)
	}
}

func run() error {
	// Connect opens an authenticated connection to the configured master.
	// The returned bot manages the network connection and receives and sends
	// private and group SMS messages on behalf of this DMR ID.
	bot, err := smsbot.Connect(master, dmrID, password)
	if err != nil {
		return fmt.Errorf("connect to BrandMeister: %w", err)
	}
	return runBot(bot)
}

// runBot contains the message-processing loop separately from connection
// setup. Keeping the loop in its own function lets tests connect it to a local
// fake server, while the actual behavior remains identical to the example.
func runBot(bot *smsbot.Bot) error {
	// Always close the connection when the loop returns, including when a
	// later receive or send operation fails.
	defer bot.Close()

	log.Printf("parrot bot connected as DMR ID %d", dmrID)

	// Keep receiving messages for as long as the bot is running. Receive blocks
	// until a message arrives or the library reports an error.
	for {
		message, err := bot.Receive()
		if err != nil {
			// Some server reports and delivery statuses are temporary. The
			// library marks these errors as retryable, so log them and continue
			// waiting for the next SMS. Other errors mean this connection can no
			// longer receive messages, so return the error from run.
			if smsbot.IsRetryable(err) {
				log.Printf("temporary SMS receive problem: %v", err)
				continue
			}
			return fmt.Errorf("receive SMS: %w", err)
		}

		// DraftReply addresses private messages back to their sender and group
		// messages back to the same talkgroup. Passing the original text repeats
		// the SMS content without changing it.
		reply := message.DraftReply(message.Text)
		log.Printf("repeating SMS from DMR ID %d: %s", message.Sender, message.Text)

		// Send transmits the drafted reply to its DMR ID or talkgroup. If sending
		// fails, return the error so the caller can see why the bot stopped.
		if err := bot.Send(reply); err != nil {
			return fmt.Errorf("send reply to DMR destination %d: %w", reply.Recipient, err)
		}
	}
}
