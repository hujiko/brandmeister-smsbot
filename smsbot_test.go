package smsbot

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/hujiko/brandmeister-smsbot/odmrtp"
)

type fakeClient struct {
	nextMessage odmrtp.Message
	nextErr     error
	sendErr     error
	closeErr    error

	nextCalls      int
	sendCalls      int
	sendGroupCalls int
	closeCalls     int
	sentTo         uint32
	sentText       string
}

func (c *fakeClient) Next(context.Context) (odmrtp.Message, error) {
	c.nextCalls++
	return c.nextMessage, c.nextErr
}

func (c *fakeClient) Send(_ context.Context, recipient uint32, text string) error {
	c.sendCalls++
	c.sentTo, c.sentText = recipient, text
	return c.sendErr
}

func (c *fakeClient) SendGroup(_ context.Context, groupID uint32, text string) error {
	c.sendGroupCalls++
	c.sentTo, c.sentText = groupID, text
	return c.sendErr
}

func (c *fakeClient) Close() error {
	c.closeCalls++
	return c.closeErr
}

func TestMessageDraftReply(t *testing.T) {
	incoming := Message{Sender: 123456, Recipient: 654321, Text: "hello"}
	got := incoming.DraftReply("hi")
	want := Message{Sender: 654321, Recipient: 123456, Text: "hi"}
	if got != want {
		t.Fatalf("DraftReply() = %#v, want %#v", got, want)
	}
	if incoming != (Message{Sender: 123456, Recipient: 654321, Text: "hello"}) {
		t.Fatalf("DraftReply() modified the original message: %#v", incoming)
	}

	groupMessage := Message{Sender: 123456, Recipient: 91, Text: "hello all", Group: true}
	groupReply := groupMessage.DraftReply("hi everyone")
	if want := (Message{Recipient: 91, Text: "hi everyone", Group: true}); groupReply != want {
		t.Fatalf("group DraftReply() = %#v, want %#v", groupReply, want)
	}
}

func TestErrorAndIsRetryable(t *testing.T) {
	tests := []struct {
		name      string
		err       error
		wantText  string
		wantRetry bool
	}{
		{name: "default message", err: &Error{Operation: "send"}, wantText: "smsbot send failed"},
		{name: "detail and retryable", err: &Error{Operation: "receive", Retryable: true, message: "temporary"}, wantText: "smsbot receive: temporary", wantRetry: true},
		{name: "wrapped library error", err: errors.New("unrelated"), wantText: "unrelated"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := tt.err.Error(); got != tt.wantText {
				t.Errorf("Error() = %q, want %q", got, tt.wantText)
			}
			if got := IsRetryable(tt.err); got != tt.wantRetry {
				t.Errorf("IsRetryable() = %t, want %t", got, tt.wantRetry)
			}
		})
	}

	wrapped := fmtWrap(&Error{Operation: "receive", Retryable: true, message: "temporary"})
	if !IsRetryable(wrapped) {
		t.Fatal("IsRetryable() = false for a wrapped retryable smsbot error")
	}
}

func TestReceiveMapsMessage(t *testing.T) {
	client := &fakeClient{nextMessage: odmrtp.Message{From: 123456, To: 91, Text: "hello", Group: true}}
	bot := &Bot{client: client, ctx: context.Background()}

	got, err := bot.Receive()
	if err != nil {
		t.Fatalf("Receive() error = %v", err)
	}
	if want := (Message{Sender: 123456, Recipient: 91, Text: "hello", Group: true}); got != want {
		t.Fatalf("Receive() = %#v, want %#v", got, want)
	}
	if client.nextCalls != 1 {
		t.Fatalf("Next() called %d times, want 1", client.nextCalls)
	}
}

func TestReceiveClassifiesErrors(t *testing.T) {
	tests := []struct {
		name      string
		cause     error
		wantRetry bool
	}{
		{name: "non-terminal server error", cause: &odmrtp.ServerError{Message: "try again"}, wantRetry: true},
		{name: "terminal server error", cause: &odmrtp.ServerError{Message: "closed", Terminal: true}},
		{name: "delivery error", cause: &odmrtp.DeliveryError{Status: 1}, wantRetry: true},
		{name: "other error", cause: errors.New("disconnected")},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			bot := &Bot{client: &fakeClient{nextErr: tt.cause}, ctx: context.Background()}
			message, err := bot.Receive()
			if err == nil {
				t.Fatal("Receive() error = nil, want an error")
			}
			if message != (Message{}) {
				t.Errorf("Receive() message = %#v, want zero value", message)
			}
			var botErr *Error
			if !errors.As(err, &botErr) {
				t.Fatalf("Receive() error type = %T, want *Error", err)
			}
			if botErr.Operation != "receive" {
				t.Errorf("Operation = %q, want receive", botErr.Operation)
			}
			if IsRetryable(err) != tt.wantRetry {
				t.Errorf("IsRetryable() = %t, want %t", IsRetryable(err), tt.wantRetry)
			}
			if !strings.Contains(err.Error(), tt.cause.Error()) {
				t.Errorf("error %q does not include cause %q", err, tt.cause)
			}
		})
	}
}

func TestSend(t *testing.T) {
	t.Run("sends recipient and text", func(t *testing.T) {
		client := &fakeClient{}
		bot := &Bot{client: client, ctx: context.Background()}
		if err := bot.Send(Message{Recipient: 123456, Text: "hello"}); err != nil {
			t.Fatalf("Send() error = %v", err)
		}
		if client.sendCalls != 1 || client.sendGroupCalls != 0 || client.sentTo != 123456 || client.sentText != "hello" {
			t.Fatalf("Send() calls = (private %d, group %d, %d, %q), want (private 1, group 0, 123456, %q)", client.sendCalls, client.sendGroupCalls, client.sentTo, client.sentText, "hello")
		}
	})

	t.Run("sends to group", func(t *testing.T) {
		client := &fakeClient{}
		bot := &Bot{client: client, ctx: context.Background()}
		if err := bot.Send(Message{Recipient: 91, Text: "hello everyone", Group: true}); err != nil {
			t.Fatalf("Send() error = %v", err)
		}
		if client.sendCalls != 0 || client.sendGroupCalls != 1 || client.sentTo != 91 || client.sentText != "hello everyone" {
			t.Fatalf("Send() calls = (private %d, group %d, %d, %q), want (private 0, group 1, 91, %q)", client.sendCalls, client.sendGroupCalls, client.sentTo, client.sentText, "hello everyone")
		}
	})

	t.Run("rejects zero recipient", func(t *testing.T) {
		client := &fakeClient{}
		bot := &Bot{client: client, ctx: context.Background()}
		err := bot.Send(Message{Text: "hello"})
		if err == nil {
			t.Fatal("Send() error = nil, want validation error")
		}
		var botErr *Error
		if !errors.As(err, &botErr) || botErr.Operation != "send" || botErr.Retryable {
			t.Fatalf("Send() error = %#v, want non-retryable send error", err)
		}
		if client.sendCalls != 0 || client.sendGroupCalls != 0 {
			t.Fatalf("underlying send methods called (private %d, group %d), want (0, 0)", client.sendCalls, client.sendGroupCalls)
		}
	})

	t.Run("wraps underlying failure", func(t *testing.T) {
		client := &fakeClient{sendErr: errors.New("network write failed")}
		bot := &Bot{client: client, ctx: context.Background()}
		err := bot.Send(Message{Recipient: 123456, Text: "hello"})
		if err == nil || !strings.Contains(err.Error(), "send to DMR ID 123456: network write failed") {
			t.Fatalf("Send() error = %v, want wrapped send error", err)
		}
		var botErr *Error
		if !errors.As(err, &botErr) || botErr.Operation != "send" || botErr.Retryable {
			t.Fatalf("Send() error = %#v, want non-retryable send error", err)
		}
	})

	t.Run("wraps group send failure", func(t *testing.T) {
		client := &fakeClient{sendErr: errors.New("group write failed")}
		bot := &Bot{client: client, ctx: context.Background()}
		err := bot.Send(Message{Recipient: 91, Text: "hello group", Group: true})
		if err == nil || !strings.Contains(err.Error(), "send to DMR group 91: group write failed") {
			t.Fatalf("Send() error = %v, want wrapped group send error", err)
		}
		var botErr *Error
		if !errors.As(err, &botErr) || botErr.Operation != "send" || botErr.Retryable {
			t.Fatalf("Send() error = %#v, want non-retryable send error", err)
		}
		if client.sendCalls != 0 || client.sendGroupCalls != 1 {
			t.Fatalf("underlying send methods called (private %d, group %d), want (0, 1)", client.sendCalls, client.sendGroupCalls)
		}
	})
}

func TestCloseRunsOnceAndCancels(t *testing.T) {
	client := &fakeClient{closeErr: errors.New("close failed")}
	ctx, cancel := context.WithCancel(context.Background())
	bot := &Bot{client: client, ctx: ctx, cancel: cancel}

	if err := bot.Close(); err == nil || err.Error() != "close failed" {
		t.Fatalf("first Close() = %v, want close failed", err)
	}
	if err := bot.Close(); err == nil || err.Error() != "close failed" {
		t.Fatalf("second Close() = %v, want the stored close error", err)
	}
	if client.closeCalls != 1 {
		t.Fatalf("underlying Close() called %d times, want 1", client.closeCalls)
	}
	if err := ctx.Err(); !errors.Is(err, context.Canceled) {
		t.Fatalf("context error = %v, want context.Canceled", err)
	}
}

func fmtWrap(err error) error {
	return fmt.Errorf("outer: %w", err)
}
