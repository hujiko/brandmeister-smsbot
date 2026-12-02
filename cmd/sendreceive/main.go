package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"os"
	"os/signal"
	"strconv"
	"syscall"

	smsbot "github.com/hujiko/brandmeister-smsbot"
)

func main() {
	if err := run(); err != nil {
		log.Fatal(err)
	}
}

func run() error {
	dmrID, err := strconv.ParseUint(os.Getenv("DMR_ID"), 10, 32)
	if err != nil || dmrID == 0 {
		return errors.New("DMR_ID must be set to your registered BrandMeister DMR ID")
	}
	password := os.Getenv("BM_PASSWORD")
	if password == "" {
		return errors.New("BM_PASSWORD must be set to your BrandMeister password")
	}
	server := os.Getenv("BM_SERVER")
	if server == "" {
		return errors.New("BM_SERVER must be set to a BrandMeister server hostname or host:port")
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	client, err := smsbot.Connect(server, uint32(dmrID), password)
	if err != nil {
		return fmt.Errorf("connect to BrandMeister: %w", err)
	}
	defer client.Close()

	type receiveResult struct {
		message smsbot.Message
		err     error
	}
	const text = "Hello from myself!"
	received := make(chan receiveResult, 1)
	go func() {
		for {
			message, err := client.Receive()
			if err != nil {
				received <- receiveResult{err: err}
				return
			}
			if message.Sender != uint32(dmrID) || message.Recipient != uint32(dmrID) || message.Text != text {
				continue
			}
			received <- receiveResult{message: message}
			return
		}
	}()

	if err := client.Send(smsbot.Message{Recipient: uint32(dmrID), Text: text}); err != nil {
		return fmt.Errorf("send SMS to DMR ID %d: %w", dmrID, err)
	}

	select {
	case result := <-received:
		if result.err != nil {
			if errors.Is(result.err, context.Canceled) {
				return nil
			}
			return fmt.Errorf("receive SMS: %w", result.err)
		}
		fmt.Printf("Received SMS from %d: %s\n", result.message.Sender, result.message.Text)
		return nil
	case <-ctx.Done():
		return nil
	}
}
