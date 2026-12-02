# BrandMeister SMS bot

A Go library for building SMS bots with BrandMeister's Open DMR Terminal
Protocol (ODMRTP). The `smsbot` package provides a small blocking API for
connecting, receiving messages, and sending replies. The `odmrtp/` package
implements the protocol underneath it.

The client owns the UDP connection, authentication, keep-alives, and SMS
encoding/decoding. It acknowledges received private SMS messages before
returning them, supporting BrandMeister TextCapture store-and-forward delivery.
Group messages are marked on `Message.Group`; `DraftReply` keeps a group reply
addressed to the same talkgroup.

The client does not subscribe to or activate talkgroups. `Receive` can only
return a group message when BrandMeister routes it to this terminal session;
`Group` identifies the message type and does not subscribe the bot to its
recipient talkgroup.

> The BrandMeister ODMRTP wiki describes this interface as a draft/incomplete
> specification. This implementation follows its documented Rewind handshake
> and `MESSAGE_TEXT` format.

## Use the library

```go
package main

import (
	"log"

	"github.com/hujiko/brandmeister-smsbot"
)

func main() {
	bot, err := smsbot.Connect("master.example.net:54006", 1234567, "hotspot-password")
	if err != nil {
		log.Fatal(err)
	}
	defer bot.Close()

	for {
		message, err := bot.Receive() // blocks until a message or an error arrives
		if err != nil {
			log.Fatal(err)
		}

		log.Printf("SMS from %d: %s", message.Sender, message.Text)
		reply := message.DraftReply("Thanks: " + message.Text)
		if err := bot.Send(reply); err != nil {
			log.Fatal(err)
		}
	}
}
```

`Connect` takes a server hostname or `host:port`, your registered DMR ID, and
the hotspot password. If the port is omitted, the default ODMRTP port `54006`
is used. A received `Message` contains `Sender`, `Recipient`, `Text`, and
`Group`. Set `Recipient` and `Text` to send a private message. Set `Group: true`
to send to the talkgroup ID in `Recipient`. `Sender` is populated by received
messages. Call `Close` to disconnect and unblock a pending `Receive`.

Errors are reported as `*smsbot.Error` with an `Operation` and a `Retryable`
flag. Use `smsbot.IsRetryable(err)` to decide whether to handle an error and
continue calling `Receive`; callers do not need to import the protocol package
to classify errors.

## Test an SMS bot

The `testkit` package starts a local fake BrandMeister server. It performs the
login handshake, injects SMS messages into the bot, and lets a test assert the
exact SMS the bot sends. No real BrandMeister account or external connection is
needed:

```go
import (
	"testing"
	"time"

	smsbot "github.com/hujiko/brandmeister-smsbot"
	"github.com/hujiko/brandmeister-smsbot/testkit"
)

func TestReply(t *testing.T) {
	const botID = 1234567
	const password = "test-password"

	server := testkit.NewServer(t, botID, password)
	bot, err := smsbot.Connect(server.Address(), botID, password)
	if err != nil {
		t.Fatal(err)
	}
	defer bot.Close()

	go func() {
		message, err := bot.Receive()
		if err == nil {
			_ = bot.Send(message.DraftReply("Thanks!"))
		}
	}()

	if err := server.InjectSMS(smsbot.Message{
		Sender:    7654321,
		Recipient: botID,
		Text:      "Hello",
	}); err != nil {
		t.Fatal(err)
	}
	server.ExpectSMS(t, smsbot.Message{
		Sender:    botID,
		Recipient: 7654321,
		Text:      "Thanks!",
	}, time.Second)
}
```

`NewServer` registers cleanup with `t`, and the DMR ID and password passed to
it must match the values passed to `smsbot.Connect`. `InjectSMS` simulates an
incoming private SMS addressed to that DMR ID or a group SMS addressed to the
talkgroup in `Recipient`. `ExpectSMS` fails the test if no outgoing SMS arrives
before its timeout or if its sender, recipient, text, or `Group` flag does not
match. A zero or negative timeout uses `testkit.DefaultTimeout`. Use
`WaitForSMS(ctx)` when you want to inspect a sent message yourself or provide
your own timeout and cancellation behavior. The exported methods are also
described in the [`testkit` package source](testkit/server.go).

## BrandMeister setup

Use a DMR ID dedicated to this bot. BrandMeister delivers an SMS to the device
where that DMR ID was last seen on the network. If you use your radio or hotspot
with the same ID, the most recently active device may receive the SMS instead
of the bot. The bot and radio therefore should not share a DMR ID.

Request an additional DMR ID for your callsign at [RadioID.net](https://radioid.net/).
Sign in to your existing RadioID account and submit a request for another ID
under that account; do not create a second account. Use the new ID for the bot
and keep your existing ID for your radio and hotspot. RadioID reviews and
approves ID requests.

Set a hotspot security password for the bot's ID in [BrandMeister
SelfCare](https://brandmeister.network/): sign in, click your callsign in the
upper-right corner, choose **SelfCare**, select the bot's **Radio ID** tab, then
find **Hotspot Security**, enter a password, and save it. This is the hotspot
security password, not your BrandMeister account password. Use the same
password when connecting this client.

Choose a master that supports ODMRTP and find its hostname from the
[BrandMeister Masters list](https://brandmeister.network/?page=masters). Open
the entry's **Status** page; use the master hostname shown there. You can also
use the hostname configured for your BrandMeister hotspot if you already know
which master it connects to. `Connect` accepts either the hostname alone or a
hostname with an explicit port; when omitted, it uses ODMRTP port `54006`.

In BrandMeister SelfCare, consider enabling **Text Capture** for the bot's
Radio ID. BrandMeister will store SMS messages while that ID is unreachable and
deliver them when it is active again, which can help avoid losing messages
during a brief connection drop. See BrandMeister's [TextCapture
announcement](https://news.brandmeister.network/new-textcapture-feature-the-sms-store-and-forward-service-you-can-now-enable-in-your-self-care/).

## Run the examples

Set the bot's DMR ID and its hotspot security password, then choose an
ODMRTP-enabled BrandMeister master:

```sh
export DMR_ID=1234567
export BM_PASSWORD='your-hotspot-password'
export BM_SERVER='master.example.net:54006'
go run ./cmd/smsbot
```

The bot replies `Received: <message text>` to each SMS; replies to group messages
go back to the same talkgroup. To send a single test message to the configured
DMR ID and print the received copy, run:

```sh
go run ./cmd/sendreceive
```

Press Ctrl-C to disconnect cleanly.
