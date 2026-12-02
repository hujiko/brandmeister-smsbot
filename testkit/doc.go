/*
Package testkit provides a local fake BrandMeister server for testing SMS bots
without connecting to a real BrandMeister master.

Create a server with the bot's DMR ID and test password, then connect the bot
normally using the server's local address:

	server := testkit.NewServer(t, botID, "test-password")
	bot, err := smsbot.Connect(server.Address(), botID, "test-password")
	if err != nil {
		t.Fatal(err)
	}
	defer bot.Close()

Inject an incoming message and wait for the bot's reply:

	if err := server.InjectSMS(smsbot.Message{
		Sender:    senderID,
		Recipient: botID,
		Text:      "Hello",
	}); err != nil {
		t.Fatal(err)
	}
	server.ExpectSMS(t, smsbot.Message{
		Sender:    botID,
		Recipient: senderID,
		Text:      "Thanks!",
	}, time.Second)

For group messages, set Group and use the talkgroup ID as Recipient. The bot
can then reply to the same talkgroup:

	if err := server.InjectSMS(smsbot.Message{
		Sender:    senderID,
		Recipient: talkgroupID,
		Text:      "Hello, group",
		Group:     true,
	}); err != nil {
		t.Fatal(err)
	}
	server.ExpectSMS(t, smsbot.Message{
		Sender:    botID,
		Recipient: talkgroupID,
		Text:      "Hello, group",
		Group:     true,
	}, time.Second)

NewServer registers itself with t.Cleanup, so the local UDP server is stopped
automatically at the end of the test. ExpectSMS fails the test if the expected
message does not arrive before the timeout or if its sender, recipient, text,
or Group flag differs. A zero or negative timeout uses DefaultTimeout. Use
WaitForSMS(ctx) if you want to inspect an outgoing message manually instead.
*/
package testkit
