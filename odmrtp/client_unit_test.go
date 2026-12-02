package odmrtp

import (
	"context"
	"crypto/sha256"
	"errors"
	"net"
	"reflect"
	"sync"
	"testing"
	"time"
)

func TestResolveServerAddress(t *testing.T) {
	tests := []struct {
		address string
		want    string
		wantErr string
	}{
		{address: "bm.example", want: "bm.example:54006"},
		{address: "127.0.0.1", want: "127.0.0.1:54006"},
		{address: "2001:db8::1", want: "[2001:db8::1]:54006"},
		{address: "[2001:db8::1]", want: "[2001:db8::1]:54006"},
		{address: "bm.example:1234", want: "bm.example:1234"},
		{address: "not:an:address", wantErr: `invalid BrandMeister server address "not:an:address": expected host or host:port`},
	}
	for _, test := range tests {
		t.Run(test.address, func(t *testing.T) {
			got, err := resolveServerAddress(test.address)
			if test.wantErr != "" {
				assertErrorMessage(t, err, test.wantErr)
				if got != "" {
					t.Fatalf("resolveServerAddress() address = %q, want empty on error", got)
				}
				return
			}
			if err != nil {
				t.Fatalf("resolveServerAddress() unexpected error: %v", err)
			}
			if got != test.want {
				t.Fatalf("resolveServerAddress() = %q, want %q", got, test.want)
			}
		})
	}
}

func TestConnectValidatesConfig(t *testing.T) {
	base := Config{ServerAddress: "localhost", DMRID: 1, Password: "secret"}
	tests := []struct {
		name    string
		edit    func(*Config)
		wantErr string
	}{
		{name: "zero DMR ID", edit: func(c *Config) { c.DMRID = 0 }, wantErr: "DMR ID must be non-zero"},
		{name: "empty password", edit: func(c *Config) { c.Password = "" }, wantErr: "BrandMeister password must not be empty"},
		{name: "empty address", edit: func(c *Config) { c.ServerAddress = "" }, wantErr: "server address must not be empty"},
		{name: "invalid address", edit: func(c *Config) { c.ServerAddress = "not:an:address" }, wantErr: `invalid BrandMeister server address "not:an:address": expected host or host:port`},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			config := base
			test.edit(&config)
			client, err := Connect(context.Background(), config)
			if client != nil {
				t.Fatalf("Connect() client = %#v, want nil for invalid config", client)
			}
			assertErrorMessage(t, err, test.wantErr)
		})
	}
}

func TestProtocolErrorStrings(t *testing.T) {
	tests := []struct {
		name string
		err  error
		want string
	}{
		{name: "report message", err: &ServerError{PacketType: typeReport, Message: " denied "}, want: "BrandMeister packet 0x0100:  denied "},
		{name: "raw payload", err: &ServerError{PacketType: typeFailureCode, Payload: []byte{0xab, 0x01}}, want: "BrandMeister packet 0x0929 (payload ab01)"},
		{name: "empty server error", err: &ServerError{PacketType: typeClose}, want: "BrandMeister packet 0x0001"},
		{name: "delivery error", err: &DeliveryError{SourceID: 12, DestinationID: 34, Status: 7}, want: "BrandMeister SMS delivery failed: source 12, destination 34, status 0x07"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if got := test.err.Error(); got != test.want {
				t.Fatalf("Error() = %q, want %q", got, test.want)
			}
		})
	}
}

func TestNextReturnsQueuedErrorsAndTerminalError(t *testing.T) {
	client := newTestClient(nil)
	defer client.stop(nil)

	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	if got, err := client.Next(canceled); got != (Message{}) || !errors.Is(err, context.Canceled) || err.Error() != "context canceled" {
		t.Fatalf("Next(canceled) = (%#v, %T %v), want zero Message and context.Canceled", got, err, err)
	}

	queued := &DeliveryError{Status: 3}
	client.errors <- queued
	if got, err := client.Next(context.Background()); got != (Message{}) || err != queued {
		t.Fatalf("Next() = (%#v, %T %v), want zero Message and queued *DeliveryError", got, err, err)
	} else if err.Error() != "BrandMeister SMS delivery failed: source 0, destination 0, status 0x03" {
		t.Fatalf("Next() error message = %q", err.Error())
	}

	terminal := &ServerError{PacketType: typeClose, Terminal: true}
	client.stop(terminal)
	if got, err := client.Next(context.Background()); got != (Message{}) || err != terminal {
		t.Fatalf("Next() after stop = (%#v, %T %v), want zero Message and terminal *ServerError", got, err, err)
	} else if !terminal.Terminal || terminal.PacketType != typeClose || terminal.Error() != "BrandMeister packet 0x0001" {
		t.Fatalf("terminal ServerError = %#v, want close packet and terminal flag", terminal)
	}

	closed := newTestClient(nil)
	closed.stop(nil)
	if got, err := closed.Next(context.Background()); got != (Message{}) || !errors.Is(err, net.ErrClosed) || err.Error() != "use of closed network connection" {
		t.Fatalf("Next() after clean stop = (%#v, %T %v), want zero Message and net.ErrClosed", got, err, err)
	}
}

func TestAuthenticateSendsChallengeResponse(t *testing.T) {
	conn := newScriptedConn()
	conn.reads <- mustPacket(t, packet{typeID: typeChallenge, data: []byte("salt")})
	conn.reads <- mustPacket(t, packet{typeID: typeKeepAlive})
	client := newTestClient(conn)
	if err := client.authenticate(context.Background(), "secret", time.Second); err != nil {
		t.Fatal(err)
	}

	first := readWrittenPacket(t, conn)
	wantVersion := []byte{1, 0, 0, 0, serviceOpenTerminal, 't', 'e', 's', 't', 0}
	wantInitial := packet{typeID: typeKeepAlive, data: wantVersion}
	if !reflect.DeepEqual(first, wantInitial) {
		t.Fatalf("initial packet = %#v, want %#v", first, wantInitial)
	}
	auth := readWrittenPacket(t, conn)
	want := sha256.Sum256([]byte("saltsecret"))
	wantAuth := packet{typeID: typeAuthentication, number: 1, data: want[:]}
	if !reflect.DeepEqual(auth, wantAuth) {
		t.Fatalf("authentication packet = %#v, want %#v", auth, wantAuth)
	}
}

func TestAuthenticateForwardsServerErrors(t *testing.T) {
	tests := []struct {
		name       string
		response   packet
		wantType   uint16
		wantText   string
		wantRaw    []byte
		wantClosed bool
		wantError  string
	}{
		{name: "report", response: packet{typeID: typeReport, data: []byte("denied")}, wantType: typeReport, wantText: "denied", wantRaw: []byte("denied"), wantError: "BrandMeister packet 0x0100: denied"},
		{name: "failure code", response: packet{typeID: typeFailureCode, data: []byte{1, 2}}, wantType: typeFailureCode, wantRaw: []byte{1, 2}, wantError: "BrandMeister packet 0x0929 (payload 0102)"},
		{name: "close", response: packet{typeID: typeClose}, wantType: typeClose, wantText: "BrandMeister rejected or closed the ODMRTP connection", wantClosed: true, wantError: "BrandMeister packet 0x0001: BrandMeister rejected or closed the ODMRTP connection"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			conn := newScriptedConn()
			conn.reads <- mustPacket(t, test.response)
			client := newTestClient(conn)
			err := client.authenticate(context.Background(), "secret", time.Second)
			var serverErr *ServerError
			if !errors.As(err, &serverErr) || err != serverErr {
				t.Fatalf("authenticate() error = %v, want *ServerError", err)
			}
			want := &ServerError{PacketType: test.wantType, Message: test.wantText, Payload: test.wantRaw, Terminal: test.wantClosed}
			if !reflect.DeepEqual(serverErr, want) {
				t.Fatalf("server error = %#v, want %#v", serverErr, want)
			}
			if got := err.Error(); got != test.wantError {
				t.Fatalf("authenticate() error message = %q, want %q", got, test.wantError)
			}
		})
	}
}

func TestAuthenticateRetriesAfterReadTimeout(t *testing.T) {
	conn := newScriptedConn()
	client := newTestClient(conn)
	result := make(chan error, 1)
	go func() { result <- client.authenticate(context.Background(), "secret", time.Second) }()
	wantKeepAlive := packet{typeID: typeKeepAlive, data: client.versionData()}
	if got := readWrittenPacket(t, conn); !reflect.DeepEqual(got, wantKeepAlive) {
		t.Fatalf("initial packet = %#v, want %#v", got, wantKeepAlive)
	}
	conn.readErrors <- scriptedTimeout{}
	wantRetry := wantKeepAlive
	wantRetry.number = 1
	if got := readWrittenPacket(t, conn); !reflect.DeepEqual(got, wantRetry) {
		t.Fatalf("retry packet = %#v, want %#v", got, wantRetry)
	}
	conn.reads <- mustPacket(t, packet{typeID: typeKeepAlive}) // Not authenticated yet.
	conn.reads <- []byte("malformed packet")                   // Ignore malformed handshake packets.
	conn.reads <- mustPacket(t, packet{typeID: typeChallenge, data: []byte("salt")})
	conn.reads <- mustPacket(t, packet{typeID: typeKeepAlive})
	if err := <-result; err != nil {
		t.Fatal(err)
	}
	wantDigest := sha256.Sum256([]byte("saltsecret"))
	wantAuthentication := packet{typeID: typeAuthentication, number: 2, data: wantDigest[:]}
	if got := readWrittenPacket(t, conn); !reflect.DeepEqual(got, wantAuthentication) {
		t.Fatalf("authentication packet = %#v, want %#v", got, wantAuthentication)
	}
}

func TestAuthenticateReturnsTimeoutAndReadErrors(t *testing.T) {
	t.Run("handshake timeout", func(t *testing.T) {
		conn := newScriptedConn()
		conn.readErrors <- scriptedTimeout{}
		client := newTestClient(conn)
		err := client.authenticate(context.Background(), "secret", -time.Second)
		assertErrorMessage(t, err, "BrandMeister ODMRTP handshake timed out after -1s")
	})
	t.Run("read error", func(t *testing.T) {
		readFailure := errors.New("read failed")
		conn := newScriptedConn()
		conn.readErrors <- readFailure
		client := newTestClient(conn)
		err := client.authenticate(context.Background(), "secret", time.Second)
		if !errors.Is(err, readFailure) || err.Error() != "read ODMRTP handshake: read failed" {
			t.Fatalf("authenticate() error = %T %v, want wrapped read failure", err, err)
		}
	})
	t.Run("context canceled", func(t *testing.T) {
		conn := newScriptedConn()
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		client := newTestClient(conn)
		err := client.authenticate(ctx, "secret", time.Second)
		if !errors.Is(err, context.Canceled) || err.Error() != "send ODMRTP keep-alive: context canceled" {
			t.Fatalf("authenticate() error = %T %v, want wrapped context.Canceled", err, err)
		}
	})
}

func TestReceiveLoopReportsErrorsAcknowledgesPrivateSMSAndStopsOnClose(t *testing.T) {
	conn := newScriptedConn()
	client := newTestClient(conn)
	go client.receiveLoop()

	conn.reads <- mustPacket(t, packet{typeID: typeReport, data: []byte("maintenance")})
	gotMessage, err := client.Next(context.Background())
	var serverErr *ServerError
	wantReport := &ServerError{PacketType: typeReport, Message: "maintenance", Payload: []byte("maintenance")}
	if gotMessage != (Message{}) || !errors.As(err, &serverErr) || err != serverErr || !reflect.DeepEqual(serverErr, wantReport) || err.Error() != "BrandMeister packet 0x0100: maintenance" {
		t.Fatalf("Next() report = (%#v, %T %v), want zero Message and %#v", gotMessage, err, err, wantReport)
	}

	conn.reads <- mustPacket(t, packet{typeID: typeFailureCode, data: []byte{0x11}})
	gotMessage, err = client.Next(context.Background())
	wantFailure := &ServerError{PacketType: typeFailureCode, Payload: []byte{0x11}}
	if gotMessage != (Message{}) || !errors.As(err, &serverErr) || err != serverErr || !reflect.DeepEqual(serverErr, wantFailure) || err.Error() != "BrandMeister packet 0x0929 (payload 11)" {
		t.Fatalf("Next() failure = (%#v, %T %v), want zero Message and %#v", gotMessage, err, err, wantFailure)
	}

	conn.reads <- mustPacket(t, packet{typeID: typeMessageStatus, data: encodeMessageStatus(10, 20, 2)})
	gotMessage, err = client.Next(context.Background())
	var deliveryErr *DeliveryError
	wantDelivery := &DeliveryError{SourceID: 10, DestinationID: 20, Status: 2}
	if gotMessage != (Message{}) || !errors.As(err, &deliveryErr) || err != deliveryErr || !reflect.DeepEqual(deliveryErr, wantDelivery) || err.Error() != "BrandMeister SMS delivery failed: source 10, destination 20, status 0x02" {
		t.Fatalf("Next() delivery = (%#v, %T %v), want zero Message and %#v", gotMessage, err, err, wantDelivery)
	}

	conn.reads <- mustPacket(t, packet{typeID: typeMessageStatus, data: encodeMessageStatus(10, 20, messageStatusSuccess)})
	conn.reads <- mustPacket(t, messagePacket(t, 30, 40, "incoming", false))
	ack := readWrittenPacket(t, conn)
	wantAck := packet{typeID: typeMessageStatus, data: encodeMessageStatus(30, 40, messageStatusSuccess)}
	if !reflect.DeepEqual(ack, wantAck) {
		t.Fatalf("ack packet = %#v, want %#v", ack, wantAck)
	}
	wantMessage := Message{From: 30, To: 40, Text: "incoming"}
	if got, err := client.Next(context.Background()); err != nil || got != wantMessage {
		t.Fatalf("Next() = (%#v, %v), want (%#v, nil)", got, err, wantMessage)
	}

	conn.reads <- mustPacket(t, packet{typeID: typeClose})
	gotMessage, err = client.Next(context.Background())
	wantClose := &ServerError{PacketType: typeClose, Message: "BrandMeister closed the ODMRTP connection", Terminal: true}
	if gotMessage != (Message{}) || !errors.As(err, &serverErr) || err != serverErr || !reflect.DeepEqual(serverErr, wantClose) || err.Error() != "BrandMeister packet 0x0001: BrandMeister closed the ODMRTP connection" {
		t.Fatalf("Next() close = (%#v, %T %v), want zero Message and %#v", gotMessage, err, err, wantClose)
	}
}

func TestReceiveLoopStopsOnMalformedPackets(t *testing.T) {
	tests := []struct {
		name   string
		packet []byte
		want   string
	}{
		{name: "packet", packet: []byte("bad"), want: "ODMRTP packet too short: 3 bytes"},
		{name: "SMS payload", packet: mustPacket(t, packet{typeID: typeMessageText, data: []byte{1}}), want: "ODMRTP message text payload too short: 1 bytes"},
		{name: "status payload", packet: mustPacket(t, packet{typeID: typeMessageStatus, data: []byte{1}}), want: "ODMRTP message status payload too short: 1 bytes"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			conn := newScriptedConn()
			client := newTestClient(conn)
			go client.receiveLoop()
			conn.reads <- test.packet
			select {
			case <-client.done:
			case <-time.After(time.Second):
				t.Fatal("receive loop did not stop")
			}
			assertErrorMessage(t, client.terminalError(), test.want)
		})
	}
}

func TestSendGroupAndSendValidation(t *testing.T) {
	conn := newScriptedConn()
	client := newTestClient(conn)
	if err := client.SendGroup(context.Background(), 91, "group"); err != nil {
		t.Fatal(err)
	}
	p := readWrittenPacket(t, conn)
	got, err := decodeMessageText(p.data)
	wantPayload, payloadErr := encodeMessageText(1, 91, "group", true)
	wantPacket := packet{typeID: typeMessageText, data: wantPayload}
	if err != nil || payloadErr != nil || got != (Message{From: 1, To: 91, Text: "group", Group: true}) || !reflect.DeepEqual(p, wantPacket) {
		t.Fatalf("SendGroup() packet = %#v, decoded message = %#v, decode error = %v; want packet %#v and complete group message", p, got, err, wantPacket)
	}
	if err := client.Send(context.Background(), 0, "bad"); err == nil || err.Error() != "destination DMR ID must be non-zero" {
		t.Fatalf("Send(zero destination) error = %T %v, want exact zero-destination error", err, err)
	}
	if err := client.Send(context.Background(), 1, string([]byte{0xff})); err == nil || err.Error() != "message text is not valid UTF-8" {
		t.Fatalf("Send(invalid UTF-8) error = %T %v, want exact UTF-8 error", err, err)
	}
	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	if err := client.Send(canceled, 2, "cancelled"); !errors.Is(err, context.Canceled) || err.Error() != "send ODMRTP SMS: context canceled" {
		t.Fatalf("Send(canceled) error = %T %v, want wrapped context.Canceled", err, err)
	}
}

func TestSendPacketFlagsSequenceAndClosedClient(t *testing.T) {
	conn := newScriptedConn()
	client := newTestClient(conn)
	for i, flags := range []uint16{0, 1, 0, 1} {
		if err := client.sendPacket(context.Background(), typeKeepAlive, flags, nil); err != nil {
			t.Fatal(err)
		}
		p := readWrittenPacket(t, conn)
		wantNumbers := []uint32{0, 0, 1, 1}
		want := packet{typeID: typeKeepAlive, flags: flags, number: wantNumbers[i]}
		if !reflect.DeepEqual(p, want) {
			t.Fatalf("sendPacket() packet = %#v, want %#v", p, want)
		}
	}
	client.stop(nil)
	if err := client.sendPacket(context.Background(), typeKeepAlive, 0, nil); !errors.Is(err, net.ErrClosed) {
		t.Fatalf("sendPacket() after stop = %v, want net.ErrClosed", err)
	}
}

func TestReportErrorRejectsFullOrStoppedQueue(t *testing.T) {
	client := newTestClient(nil)
	reported := &ServerError{PacketType: typeReport, Message: "maintenance"}
	if !client.reportError(reported) {
		t.Fatal("reportError() returned false for an available queue slot")
	}
	if got := <-client.errors; got != reported || got.Error() != "BrandMeister packet 0x0100: maintenance" {
		t.Fatalf("reported error = %T %v, want original *ServerError", got, got)
	}
	for i := 0; i < cap(client.errors); i++ {
		client.errors <- errors.New("queued")
	}
	if client.reportError(errors.New("overflow")) {
		t.Fatal("reportError() accepted an error into a full queue")
	}
	client.stop(nil)
	if client.reportError(errors.New("after stop")) {
		t.Fatal("reportError() accepted an error after stop")
	}
}

func TestKeepAliveLoopAndClose(t *testing.T) {
	conn := newScriptedConn()
	client := newTestClient(conn)
	client.keepAliveInterval = time.Millisecond
	go client.keepAliveLoop()
	wantKeepAlive := packet{typeID: typeKeepAlive, data: client.versionData()}
	if p := readWrittenPacket(t, conn); !reflect.DeepEqual(p, wantKeepAlive) {
		t.Fatalf("keep-alive packet = %#v, want %#v", p, wantKeepAlive)
	}
	if err := client.Close(); err != nil {
		t.Fatal(err)
	}
	if p := readWrittenPacket(t, conn); !reflect.DeepEqual(p, (packet{typeID: typeClose, number: 1})) {
		t.Fatalf("close packet = %#v, want close packet with number 1 and no payload", p)
	}
	if err := client.Close(); err != nil {
		t.Fatalf("second Close() = %v, want nil", err)
	}
}

func TestCloseReturnsWriteError(t *testing.T) {
	conn := newScriptedConn()
	conn.writeErr = errors.New("write failed")
	client := newTestClient(conn)
	if err := client.Close(); err != conn.writeErr || err.Error() != "write failed" {
		t.Fatalf("Close() error = %T %v, want original write error with message %q", err, err, "write failed")
	}
}

func newTestClient(conn net.Conn) *Client {
	if conn == nil {
		conn = newScriptedConn()
	}
	return &Client{
		conn:              conn,
		keepAliveInterval: time.Hour,
		dmrID:             1,
		description:       "test",
		messages:          make(chan Message, 4),
		errors:            make(chan error, 4),
		done:              make(chan struct{}),
	}
}

func newScriptedConn() *scriptedConn {
	return &scriptedConn{
		reads:      make(chan []byte, 16),
		readErrors: make(chan error, 4),
		writes:     make(chan []byte, 16),
		closed:     make(chan struct{}),
	}
}

type scriptedConn struct {
	reads      chan []byte
	readErrors chan error
	writes     chan []byte
	closed     chan struct{}
	close      sync.Once
	writeErr   error
}

func (c *scriptedConn) Read(buffer []byte) (int, error) {
	select {
	case data := <-c.reads:
		return copy(buffer, data), nil
	case err := <-c.readErrors:
		return 0, err
	case <-c.closed:
		return 0, net.ErrClosed
	}
}

func (c *scriptedConn) Write(data []byte) (int, error) {
	if c.writeErr != nil {
		return 0, c.writeErr
	}
	c.writes <- append([]byte(nil), data...)
	return len(data), nil
}

func (c *scriptedConn) Close() error {
	c.close.Do(func() { close(c.closed) })
	return nil
}

func (*scriptedConn) LocalAddr() net.Addr              { return scriptedAddr("local") }
func (*scriptedConn) RemoteAddr() net.Addr             { return scriptedAddr("remote") }
func (*scriptedConn) SetDeadline(time.Time) error      { return nil }
func (*scriptedConn) SetReadDeadline(time.Time) error  { return nil }
func (*scriptedConn) SetWriteDeadline(time.Time) error { return nil }

type scriptedAddr string

func (a scriptedAddr) Network() string { return "scripted" }
func (a scriptedAddr) String() string  { return string(a) }

type scriptedTimeout struct{}

func (scriptedTimeout) Error() string   { return "scripted timeout" }
func (scriptedTimeout) Timeout() bool   { return true }
func (scriptedTimeout) Temporary() bool { return true }

func mustPacket(t *testing.T, p packet) []byte {
	t.Helper()
	wire, err := marshalPacket(p)
	if err != nil {
		t.Fatal(err)
	}
	return wire
}

func messagePacket(t *testing.T, from, to uint32, text string, group bool) packet {
	t.Helper()
	data, err := encodeMessageText(from, to, text, group)
	if err != nil {
		t.Fatal(err)
	}
	return packet{typeID: typeMessageText, data: data}
}

func readWrittenPacket(t *testing.T, conn *scriptedConn) packet {
	t.Helper()
	select {
	case wire := <-conn.writes:
		p, err := unmarshalPacket(wire)
		if err != nil {
			t.Fatal(err)
		}
		return p
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for packet write")
		return packet{}
	}
}

func assertErrorMessage(t *testing.T, err error, want string) {
	t.Helper()
	if err == nil {
		t.Fatalf("error = nil, want %q", want)
	}
	if got := err.Error(); got != want {
		t.Fatalf("error message = %q, want %q (type %T)", got, want, err)
	}
}

var _ net.Conn = (*scriptedConn)(nil)
