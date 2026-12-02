// Package odmrtp implements BrandMeister's Open DMR Terminal Protocol SMS
// client.
package odmrtp

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
	"net"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	DefaultPort              = 54006
	defaultKeepAliveInterval = 5 * time.Second
	defaultHandshakeTimeout  = 10 * time.Second
)

// Config contains the credentials and connection settings for an ODMRTP client.
type Config struct {
	ServerAddress     string
	DMRID             uint32
	Password          string
	Description       string
	KeepAliveInterval time.Duration
	HandshakeTimeout  time.Duration
}

// Message is an SMS received from or sent to a DMR station.
type Message struct {
	From  uint32
	To    uint32
	Text  string
	Group bool
}

// ServerError contains a protocol error or report packet received from
// BrandMeister. Payload preserves its original data for protocol-specific
// inspection.
type ServerError struct {
	PacketType uint16
	Message    string
	Payload    []byte
	Terminal   bool
}

func (e *ServerError) Error() string {
	if e.Message != "" {
		return fmt.Sprintf("BrandMeister packet 0x%04x: %s", e.PacketType, e.Message)
	}
	if len(e.Payload) != 0 {
		return fmt.Sprintf("BrandMeister packet 0x%04x (payload %x)", e.PacketType, e.Payload)
	}
	return fmt.Sprintf("BrandMeister packet 0x%04x", e.PacketType)
}

// DeliveryError reports a failed SMS delivery status from BrandMeister.
type DeliveryError struct {
	SourceID      uint32
	DestinationID uint32
	Status        uint8
}

func (e *DeliveryError) Error() string {
	return fmt.Sprintf("BrandMeister SMS delivery failed: source %d, destination %d, status 0x%02x", e.SourceID, e.DestinationID, e.Status)
}

// Client connects to a BrandMeister server using Open DMR Terminal Protocol.
// It acknowledges received private SMS messages before returning them from Next.
type Client struct {
	conn net.Conn

	keepAliveInterval time.Duration
	dmrID             uint32
	description       string

	messages chan Message
	errors   chan error
	done     chan struct{}

	writeMu  sync.Mutex
	errorMu  sync.Mutex
	sequence [2]uint32
	stopOnce sync.Once
	errMu    sync.Mutex
	err      error
}

// Connect authenticates with BrandMeister and starts receiving messages.
func Connect(ctx context.Context, config Config) (*Client, error) {
	if config.DMRID == 0 {
		return nil, errors.New("DMR ID must be non-zero")
	}
	if config.Password == "" {
		return nil, errors.New("BrandMeister password must not be empty")
	}
	if config.ServerAddress == "" {
		return nil, errors.New("server address must not be empty")
	}

	if config.KeepAliveInterval <= 0 {
		config.KeepAliveInterval = defaultKeepAliveInterval
	}
	if config.HandshakeTimeout <= 0 {
		config.HandshakeTimeout = defaultHandshakeTimeout
	}
	if config.Description == "" {
		config.Description = "brandmeister-smsbot"
	}

	address, err := resolveServerAddress(config.ServerAddress)
	if err != nil {
		return nil, err
	}

	conn, err := (&net.Dialer{}).DialContext(ctx, "udp", address)
	if err != nil {
		return nil, fmt.Errorf("connect to BrandMeister at %s: %w", address, err)
	}

	client := &Client{
		conn:              conn,
		keepAliveInterval: config.KeepAliveInterval,
		dmrID:             config.DMRID,
		description:       config.Description,
		messages:          make(chan Message, 32),
		errors:            make(chan error, 16),
		done:              make(chan struct{}),
	}
	if err := client.authenticate(ctx, config.Password, config.HandshakeTimeout); err != nil {
		_ = conn.Close()
		return nil, err
	}

	go client.receiveLoop()
	go client.keepAliveLoop()
	return client, nil
}

func resolveServerAddress(address string) (string, error) {
	if _, _, err := net.SplitHostPort(address); err == nil {
		return address, nil
	}
	host := strings.Trim(address, "[]")
	if strings.Contains(host, ":") && net.ParseIP(host) == nil {
		return "", fmt.Errorf("invalid BrandMeister server address %q: expected host or host:port", address)
	}
	return net.JoinHostPort(host, strconv.Itoa(DefaultPort)), nil
}

// Next blocks until an SMS arrives, a server-reported error arrives, the
// context is cancelled, or the client fails. A server-reported error is
// returned with a zero Message; the connection can remain usable, so callers
// may call Next again after handling it. A terminal ServerError marks a
// connection that has been closed by BrandMeister.
func (c *Client) Next(ctx context.Context) (Message, error) {
	select {
	case message := <-c.messages:
		return message, nil
	case err, ok := <-c.errors:
		if ok {
			return Message{}, err
		}
		return Message{}, c.terminalError()
	case <-ctx.Done():
		return Message{}, ctx.Err()
	case <-c.done:
		select {
		case err, ok := <-c.errors:
			if ok {
				return Message{}, err
			}
		default:
		}
		return Message{}, c.terminalError()
	}
}

// Send sends a private SMS to a DMR ID.
func (c *Client) Send(ctx context.Context, destinationID uint32, text string) error {
	return c.sendMessage(ctx, destinationID, text, false)
}

// SendGroup sends an SMS to a talkgroup.
func (c *Client) SendGroup(ctx context.Context, groupID uint32, text string) error {
	return c.sendMessage(ctx, groupID, text, true)
}

// Close disconnects the client.
func (c *Client) Close() error {
	if c.isDone() {
		return nil
	}
	closePacketErr := c.sendPacket(context.Background(), typeClose, 0, nil)
	c.stop(closePacketErr)
	if closePacketErr != nil {
		return closePacketErr
	}
	return nil
}

func (c *Client) authenticate(ctx context.Context, password string, timeout time.Duration) error {
	deadline := time.Now().Add(timeout)
	if contextDeadline, ok := ctx.Deadline(); ok && contextDeadline.Before(deadline) {
		deadline = contextDeadline
	}
	if err := c.conn.SetDeadline(deadline); err != nil {
		return fmt.Errorf("set ODMRTP handshake deadline: %w", err)
	}

	stopCancellation := context.AfterFunc(ctx, func() {
		_ = c.conn.Close()
	})
	defer stopCancellation()

	if err := c.sendPacket(ctx, typeKeepAlive, 0, c.versionData()); err != nil {
		return fmt.Errorf("send ODMRTP keep-alive: %w", err)
	}

	buffer := make([]byte, 65535)
	authenticated := false
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		n, err := c.conn.Read(buffer)
		if err != nil {
			if timeoutError, ok := err.(net.Error); ok && timeoutError.Timeout() {
				if ctx.Err() != nil {
					return ctx.Err()
				}
				if time.Now().After(deadline) {
					return fmt.Errorf("BrandMeister ODMRTP handshake timed out after %s", timeout)
				}
				if err := c.sendPacket(ctx, typeKeepAlive, 0, c.versionData()); err != nil {
					return fmt.Errorf("retry ODMRTP keep-alive: %w", err)
				}
				continue
			}
			if ctx.Err() != nil {
				return ctx.Err()
			}
			return fmt.Errorf("read ODMRTP handshake: %w", err)
		}

		p, err := unmarshalPacket(buffer[:n])
		if err != nil {
			continue
		}
		switch p.typeID {
		case typeChallenge:
			digestInput := make([]byte, 0, len(p.data)+len(password))
			digestInput = append(digestInput, p.data...)
			digestInput = append(digestInput, password...)
			digest := sha256.Sum256(digestInput)
			if err := c.sendPacket(ctx, typeAuthentication, 0, digest[:]); err != nil {
				return fmt.Errorf("send ODMRTP authentication: %w", err)
			}
			authenticated = true
		case typeKeepAlive:
			if authenticated {
				if err := c.conn.SetDeadline(time.Time{}); err != nil {
					return fmt.Errorf("clear ODMRTP handshake deadline: %w", err)
				}
				return nil
			}
		case typeReport, typeFailureCode:
			return serverErrorFromPacket(p)
		case typeClose:
			return &ServerError{
				PacketType: typeClose,
				Message:    "BrandMeister rejected or closed the ODMRTP connection",
				Terminal:   true,
			}
		}
	}
}

func (c *Client) versionData() []byte {
	description := []byte(c.description)
	data := make([]byte, 6+len(description))
	binary.LittleEndian.PutUint32(data[:4], c.dmrID)
	data[4] = serviceOpenTerminal
	copy(data[5:], description)
	// REWIND version descriptions are NUL-terminated.
	return data
}

func (c *Client) receiveLoop() {
	buffer := make([]byte, 65535)
	for {
		n, err := c.conn.Read(buffer)
		if err != nil {
			if c.isDone() {
				return
			}
			c.stop(fmt.Errorf("read ODMRTP packet: %w", err))
			return
		}

		p, err := unmarshalPacket(buffer[:n])
		if err != nil {
			c.stop(err)
			return
		}
		switch p.typeID {
		case typeReport, typeFailureCode:
			if !c.reportError(serverErrorFromPacket(p)) {
				c.stop(errors.New("ODMRTP server error queue is full"))
				return
			}
		case typeMessageText:
			message, err := decodeMessageText(p.data)
			if err != nil {
				c.stop(err)
				return
			}
			if !message.Group {
				status := encodeMessageStatus(message.From, message.To, messageStatusSuccess)
				if err := c.sendPacket(context.Background(), typeMessageStatus, 0, status); err != nil {
					c.stop(fmt.Errorf("acknowledge received ODMRTP SMS: %w", err))
					return
				}
			}
			select {
			case c.messages <- message:
			case <-c.done:
				return
			}
		case typeClose:
			c.stop(&ServerError{
				PacketType: typeClose,
				Message:    "BrandMeister closed the ODMRTP connection",
				Terminal:   true,
			})
			return
		case typeMessageStatus:
			sourceID, destinationID, status, err := decodeMessageStatus(p.data)
			if err != nil {
				c.stop(err)
				return
			}
			if status != messageStatusSuccess && !c.reportError(&DeliveryError{
				SourceID:      sourceID,
				DestinationID: destinationID,
				Status:        status,
			}) {
				c.stop(errors.New("ODMRTP server error queue is full"))
				return
			}
		}
	}
}

func serverErrorFromPacket(p packet) *ServerError {
	serverErr := &ServerError{
		PacketType: p.typeID,
		Payload:    append([]byte(nil), p.data...),
	}
	if p.typeID == typeReport {
		serverErr.Message = strings.TrimSpace(string(p.data))
	}
	return serverErr
}

func (c *Client) reportError(err error) bool {
	c.errorMu.Lock()
	defer c.errorMu.Unlock()
	select {
	case <-c.done:
		return false
	default:
	}
	select {
	case c.errors <- err:
		return true
	default:
		return false
	}
}

func (c *Client) keepAliveLoop() {
	ticker := time.NewTicker(c.keepAliveInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ticker.C:
			if err := c.sendPacket(context.Background(), typeKeepAlive, 0, c.versionData()); err != nil {
				c.stop(fmt.Errorf("send ODMRTP keep-alive: %w", err))
				return
			}
		case <-c.done:
			return
		}
	}
}

func (c *Client) sendMessage(ctx context.Context, destinationID uint32, text string, group bool) error {
	if destinationID == 0 {
		return errors.New("destination DMR ID must be non-zero")
	}
	data, err := encodeMessageText(c.dmrID, destinationID, text, group)
	if err != nil {
		return err
	}
	if err := c.sendPacket(ctx, typeMessageText, 0, data); err != nil {
		return fmt.Errorf("send ODMRTP SMS: %w", err)
	}
	return nil
}

func (c *Client) sendPacket(ctx context.Context, typeID, flags uint16, data []byte) error {
	if err := ctx.Err(); err != nil {
		return err
	}

	c.writeMu.Lock()
	defer c.writeMu.Unlock()

	select {
	case <-c.done:
		return net.ErrClosed
	default:
	}

	if deadline, ok := ctx.Deadline(); ok {
		if err := c.conn.SetWriteDeadline(deadline); err != nil {
			return err
		}
		defer c.conn.SetWriteDeadline(time.Time{})
	}

	counterIndex := 0
	if flags&1 != 0 {
		counterIndex = 1
	}
	wire, err := marshalPacket(packet{
		typeID: typeID,
		flags:  flags,
		number: c.sequence[counterIndex],
		data:   data,
	})
	if err != nil {
		return err
	}
	if _, err := c.conn.Write(wire); err != nil {
		return err
	}
	c.sequence[counterIndex]++
	return nil
}

func (c *Client) stop(err error) {
	c.stopOnce.Do(func() {
		c.errMu.Lock()
		c.err = err
		c.errMu.Unlock()
		c.errorMu.Lock()
		close(c.done)
		close(c.errors)
		c.errorMu.Unlock()
		_ = c.conn.Close()
	})
}

func (c *Client) terminalError() error {
	c.errMu.Lock()
	defer c.errMu.Unlock()
	if c.err != nil {
		return c.err
	}
	return net.ErrClosed
}

func (c *Client) isDone() bool {
	select {
	case <-c.done:
		return true
	default:
		return false
	}
}
