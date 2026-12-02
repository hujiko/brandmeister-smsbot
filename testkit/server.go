package testkit

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
	"net"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf16"
	"unicode/utf8"

	smsbot "github.com/hujiko/brandmeister-smsbot"
)

const (
	protocolSignature = "REWIND01"
	headerSize        = 18
	packetKeepAlive   = 0x0000
	packetClose       = 0x0001
	packetChallenge   = 0x0002
	packetAuth        = 0x0003
	packetMessageText = 0x0a10
	packetMessageAck  = 0x0a11
	groupDestination  = 0x8000
	challengeText     = "smsbot-test-challenge"
)

// DefaultTimeout is used by ExpectSMS when its timeout argument is zero or
// negative.
const DefaultTimeout = 3 * time.Second

// Server is a local UDP server that performs the ODMRTP login handshake,
// accepts SMS messages sent by the bot, and can inject SMS into the bot.
type Server struct {
	conn     *net.UDPConn
	dmrID    uint32
	password string
	address  string

	ready chan struct{}
	done  chan struct{}
	sent  chan smsbot.Message

	mu      sync.Mutex
	remote  *net.UDPAddr
	err     error
	closing atomic.Bool
	close   sync.Once
}

// NewServer starts a local fake BrandMeister server for a test. It uses dmrID
// as the bot's own ID and password as the expected hotspot password. The
// server is automatically closed when t finishes.
func NewServer(t testing.TB, dmrID uint32, password string) *Server {
	t.Helper()
	if dmrID == 0 {
		t.Fatal("testkit: DMR ID must be non-zero")
	}
	if password == "" {
		t.Fatal("testkit: password must not be empty")
	}

	conn, err := net.ListenUDP("udp", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatalf("testkit: start local server: %v", err)
	}

	server := &Server{
		conn:     conn,
		dmrID:    dmrID,
		password: password,
		address:  conn.LocalAddr().String(),
		ready:    make(chan struct{}),
		done:     make(chan struct{}),
		sent:     make(chan smsbot.Message, 32),
	}
	go server.serve()
	t.Cleanup(func() {
		if err := server.Close(); err != nil {
			t.Errorf("testkit: close local server: %v", err)
		}
	})
	return server
}

// Address returns the local address to pass to smsbot.Connect.
func (s *Server) Address() string {
	return s.address
}

// InjectSMS delivers an SMS to the bot under test. Set Sender to the simulated
// sender's DMR ID, Recipient to the bot's DMR ID for a private message or the
// target talkgroup ID for a group message, and Text to the SMS body.
func (s *Server) InjectSMS(message smsbot.Message) error {
	if message.Sender == 0 || message.Recipient == 0 {
		return errors.New("testkit: SMS sender and recipient must be non-zero")
	}
	if !message.Group && message.Recipient != s.dmrID {
		return fmt.Errorf("testkit: SMS recipient %d does not match server DMR ID %d", message.Recipient, s.dmrID)
	}
	if !utf8.ValidString(message.Text) {
		return errors.New("testkit: SMS text is not valid UTF-8")
	}
	if err := s.waitUntilReady(); err != nil {
		return err
	}

	payload, err := encodeMessage(message.Sender, message.Recipient, message.Text, message.Group)
	if err != nil {
		return err
	}
	return s.writeToBot(wirePacket{packetType: packetMessageText, payload: payload})
}

// WaitForSMS blocks until the bot sends an SMS, the context is cancelled, or
// the fake server stops. Tests can compare the returned message with the
// expected sender, recipient, and text.
func (s *Server) WaitForSMS(ctx context.Context) (smsbot.Message, error) {
	select {
	case message := <-s.sent:
		return message, nil
	case <-s.done:
		return smsbot.Message{}, s.serverError()
	case <-ctx.Done():
		return smsbot.Message{}, ctx.Err()
	}
}

// ExpectSMS waits for the exact SMS expected from the bot and fails t if the
// message is not received before timeout, or if any of its fields differ.
// Use WaitForSMS instead when a test needs to inspect the message itself.
func (s *Server) ExpectSMS(t testing.TB, want smsbot.Message, timeout time.Duration) {
	t.Helper()
	if timeout <= 0 {
		timeout = DefaultTimeout
	}
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()

	got, err := s.WaitForSMS(ctx)
	if err != nil {
		t.Fatalf("testkit: waiting for outgoing SMS: %v", err)
	}
	if got != want {
		t.Fatalf("testkit: outgoing SMS = %#v, want %#v", got, want)
	}
}

// Close stops the fake server. NewServer also registers Close with t.Cleanup.
func (s *Server) Close() error {
	var closeErr error
	s.close.Do(func() {
		s.closing.Store(true)
		closeErr = s.conn.Close()
		<-s.done
	})
	if errors.Is(closeErr, net.ErrClosed) {
		return nil
	}
	return closeErr
}

func (s *Server) serve() {
	defer close(s.done)
	remote, first, err := s.readPacket()
	if err != nil {
		s.setError(err)
		return
	}
	if first.packetType != packetKeepAlive || len(first.payload) < 5 {
		_ = s.writePacket(remote, wirePacket{packetType: packetClose})
		s.setError(errors.New("testkit: invalid initial ODMRTP packet"))
		return
	}
	if got := binary.LittleEndian.Uint32(first.payload[:4]); got != s.dmrID {
		_ = s.writePacket(remote, wirePacket{packetType: packetClose})
		s.setError(fmt.Errorf("testkit: connected DMR ID %d, want %d", got, s.dmrID))
		return
	}

	s.mu.Lock()
	s.remote = remote
	s.mu.Unlock()
	if err := s.writePacket(remote, wirePacket{packetType: packetChallenge, payload: []byte(challengeText)}); err != nil {
		s.setError(err)
		return
	}

	_, authentication, err := s.readPacket()
	if err != nil {
		s.setError(err)
		return
	}
	expected := sha256.Sum256([]byte(challengeText + s.password))
	if authentication.packetType != packetAuth || string(authentication.payload) != string(expected[:]) {
		_ = s.writePacket(remote, wirePacket{packetType: packetClose})
		s.setError(errors.New("testkit: client sent invalid authentication data"))
		return
	}
	if err := s.writePacket(remote, wirePacket{packetType: packetKeepAlive}); err != nil {
		s.setError(err)
		return
	}
	close(s.ready)

	for {
		_, incoming, err := s.readPacket()
		if err != nil {
			if !s.closing.Load() {
				s.setError(err)
			}
			return
		}
		switch incoming.packetType {
		case packetKeepAlive, packetMessageAck:
			// These packets are part of normal connection maintenance and SMS
			// delivery. Tests only need to observe the actual outgoing SMS.
		case packetClose:
			return
		case packetMessageText:
			message, err := decodeMessage(incoming.payload)
			if err != nil {
				s.setError(err)
				return
			}
			select {
			case s.sent <- message:
			default:
				s.setError(errors.New("testkit: outgoing SMS queue is full"))
				return
			}
		}
	}
}

func (s *Server) waitUntilReady() error {
	select {
	case <-s.ready:
		return nil
	case <-s.done:
		return s.serverError()
	}
}

func (s *Server) readPacket() (*net.UDPAddr, wirePacket, error) {
	buffer := make([]byte, 65535)
	n, remote, err := s.conn.ReadFromUDP(buffer)
	if err != nil {
		return nil, wirePacket{}, err
	}
	packet, err := decodePacket(buffer[:n])
	return remote, packet, err
}

func (s *Server) writeToBot(packet wirePacket) error {
	s.mu.Lock()
	remote := s.remote
	if remote != nil {
		copyOfRemote := *remote
		copyOfRemote.IP = append(net.IP(nil), remote.IP...)
		remote = &copyOfRemote
	}
	s.mu.Unlock()
	if remote == nil {
		return errors.New("testkit: bot address is not available")
	}
	return s.writePacket(remote, packet)
}

func (s *Server) writePacket(remote *net.UDPAddr, packet wirePacket) error {
	data, err := encodePacket(packet)
	if err != nil {
		return err
	}
	_, err = s.conn.WriteToUDP(data, remote)
	return err
}

func (s *Server) setError(err error) {
	if err == nil || s.closing.Load() {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.err == nil {
		s.err = err
	}
}

func (s *Server) serverError() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.err != nil {
		return s.err
	}
	return errors.New("testkit: local server stopped")
}

type wirePacket struct {
	packetType uint16
	payload    []byte
}

func encodePacket(packet wirePacket) ([]byte, error) {
	if len(packet.payload) > 0xffff {
		return nil, errors.New("testkit: packet payload is too large")
	}
	data := make([]byte, headerSize+len(packet.payload))
	copy(data[:8], protocolSignature)
	binary.LittleEndian.PutUint16(data[8:10], packet.packetType)
	binary.LittleEndian.PutUint16(data[16:18], uint16(len(packet.payload)))
	copy(data[headerSize:], packet.payload)
	return data, nil
}

func decodePacket(data []byte) (wirePacket, error) {
	if len(data) < headerSize || string(data[:8]) != protocolSignature {
		return wirePacket{}, errors.New("testkit: invalid ODMRTP packet")
	}
	length := int(binary.LittleEndian.Uint16(data[16:18]))
	if length != len(data)-headerSize {
		return wirePacket{}, errors.New("testkit: invalid ODMRTP payload length")
	}
	return wirePacket{
		packetType: binary.LittleEndian.Uint16(data[8:10]),
		payload:    append([]byte(nil), data[headerSize:]...),
	}, nil
}

func encodeMessage(sender, recipient uint32, text string, group bool) ([]byte, error) {
	units := utf16.Encode([]rune(text))
	length := len(units) * 2
	if length > 0xffff {
		return nil, errors.New("testkit: SMS text is too large")
	}
	payload := make([]byte, 16+length)
	binary.LittleEndian.PutUint32(payload[4:8], sender)
	binary.LittleEndian.PutUint32(payload[8:12], recipient)
	if group {
		binary.LittleEndian.PutUint16(payload[12:14], groupDestination)
	}
	binary.LittleEndian.PutUint16(payload[14:16], uint16(length))
	for i, unit := range units {
		binary.LittleEndian.PutUint16(payload[16+i*2:], unit)
	}
	return payload, nil
}

func decodeMessage(payload []byte) (smsbot.Message, error) {
	if len(payload) < 16 {
		return smsbot.Message{}, errors.New("testkit: SMS packet is too short")
	}
	length := int(binary.LittleEndian.Uint16(payload[14:16]))
	if length%2 != 0 || len(payload) != 16+length {
		return smsbot.Message{}, errors.New("testkit: invalid SMS text length")
	}
	units := make([]uint16, length/2)
	for i := range units {
		units[i] = binary.LittleEndian.Uint16(payload[16+i*2:])
	}
	return smsbot.Message{
		Sender:    binary.LittleEndian.Uint32(payload[4:8]),
		Recipient: binary.LittleEndian.Uint32(payload[8:12]),
		Text:      string(utf16.Decode(units)),
		Group:     binary.LittleEndian.Uint16(payload[12:14])&groupDestination != 0,
	}, nil
}
