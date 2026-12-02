// Package smsbot provides a simple API for building SMS bots on BrandMeister.
package smsbot

import (
	"context"
	"errors"
	"fmt"
	"sync"

	"github.com/hujiko/brandmeister-smsbot/odmrtp"
)

// Message is an SMS received from or sent to a DMR station or talkgroup. Sender
// is populated for received messages. Set Recipient, Text, and Group when
// sending a message.
type Message struct {
	Sender    uint32
	Recipient uint32
	Text      string
	Group     bool
}

// DraftReply creates a reply addressed to the sender. For a group message, the
// reply is addressed to the same group instead.
func (m Message) DraftReply(replyText string) Message {
	if m.Group {
		return Message{
			Recipient: m.Recipient,
			Text:      replyText,
			Group:     true,
		}
	}
	return Message{
		Sender:    m.Recipient,
		Recipient: m.Sender,
		Text:      replyText,
	}
}

// Error describes an error returned by the smsbot library. Retryable reports
// whether a caller can handle the error and try the operation again.
type Error struct {
	Operation string
	Retryable bool
	message   string
}

func (e *Error) Error() string {
	if e.message == "" {
		return fmt.Sprintf("smsbot %s failed", e.Operation)
	}
	return fmt.Sprintf("smsbot %s: %s", e.Operation, e.message)
}

// IsRetryable reports whether err is a retryable SMS bot error.
func IsRetryable(err error) bool {
	var botErr *Error
	return errors.As(err, &botErr) && botErr.Retryable
}

// Bot is an authenticated BrandMeister SMS connection.
type odmrtpClient interface {
	Next(context.Context) (odmrtp.Message, error)
	Send(context.Context, uint32, string) error
	SendGroup(context.Context, uint32, string) error
	Close() error
}

type Bot struct {
	client odmrtpClient
	ctx    context.Context
	cancel context.CancelFunc

	closeOnce sync.Once
	closeErr  error
}

// Connect connects to a BrandMeister server using the server address, DMR ID,
// and hotspot password. The server address may omit the port, in which case
// the default ODMRTP port is used.
func Connect(server string, dmrID uint32, hotspotPassword string) (*Bot, error) {
	ctx, cancel := context.WithCancel(context.Background())
	client, err := odmrtp.Connect(ctx, odmrtp.Config{
		ServerAddress: server,
		DMRID:         dmrID,
		Password:      hotspotPassword,
		Description:   "brandmeister-smsbot",
	})
	if err != nil {
		cancel()
		return nil, newError("connect", false, err)
	}

	return &Bot{client: client, ctx: ctx, cancel: cancel}, nil
}

// Receive blocks until an SMS or an error is received. Call Receive again
// after handling a non-terminal server or delivery error.
func (b *Bot) Receive() (Message, error) {
	message, err := b.client.Next(b.ctx)
	if err != nil {
		return Message{}, newError("receive", isRetryableProtocolError(err), err)
	}
	return Message{
		Sender:    message.From,
		Recipient: message.To,
		Text:      message.Text,
		Group:     message.Group,
	}, nil
}

// Send sends an SMS to message.Recipient containing message.Text. If Group is
// true, Recipient is treated as a talkgroup ID.
func (b *Bot) Send(message Message) error {
	if message.Recipient == 0 {
		return newError("send", false, errors.New("SMS recipient must be non-zero"))
	}
	if message.Group {
		if err := b.client.SendGroup(b.ctx, message.Recipient, message.Text); err != nil {
			return newError("send", false, fmt.Errorf("send to DMR group %d: %w", message.Recipient, err))
		}
		return nil
	}
	if err := b.client.Send(b.ctx, message.Recipient, message.Text); err != nil {
		return newError("send", false, fmt.Errorf("send to DMR ID %d: %w", message.Recipient, err))
	}
	return nil
}

func newError(operation string, retryable bool, err error) *Error {
	return &Error{Operation: operation, Retryable: retryable, message: err.Error()}
}

func isRetryableProtocolError(err error) bool {
	var serverErr *odmrtp.ServerError
	var deliveryErr *odmrtp.DeliveryError
	return (errors.As(err, &serverErr) && !serverErr.Terminal) || errors.As(err, &deliveryErr)
}

// Close disconnects from BrandMeister and unblocks any pending Receive call.
func (b *Bot) Close() error {
	b.closeOnce.Do(func() {
		b.closeErr = b.client.Close()
		b.cancel()
	})
	return b.closeErr
}
