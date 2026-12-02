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
	go func() {
		<-ctx.Done()
		_ = client.Close()
	}()

	log.Printf("connected to BrandMeister as DMR ID %d", dmrID)
	for {
		message, err := client.Receive()
		if err != nil {
			if ctx.Err() != nil {
				return nil
			}
			if smsbot.IsRetryable(err) {
				log.Printf("BrandMeister reported: %v", err)
				continue
			}
			return fmt.Errorf("receive SMS: %w", err)
		}

		log.Printf("SMS from %d: %s", message.Sender, message.Text)
		reply := message.DraftReply("Received: " + message.Text)
		if err := client.Send(reply); err != nil {
			return fmt.Errorf("reply to DMR ID %d: %w", message.Sender, err)
		}
	}
}
