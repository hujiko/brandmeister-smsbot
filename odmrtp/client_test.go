package odmrtp

import (
	"context"
	"crypto/sha256"
	"fmt"
	"net"
	"reflect"
	"testing"
	"time"
)

func TestConnectSendAndReceive(t *testing.T) {
	server, err := net.ListenUDP("udp", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	defer server.Close()

	serverErrors := make(chan error, 1)
	go func() {
		remote, first, err := readServerPacket(server)
		if err != nil {
			serverErrors <- err
			return
		}
		wantVersion := []byte{0x40, 0xe2, 0x01, 0x00, serviceOpenTerminal}
		wantVersion = append(wantVersion, []byte("brandmeister-smsbot")...)
		wantVersion = append(wantVersion, 0)
		wantFirst := packet{typeID: typeKeepAlive, data: wantVersion}
		if !reflect.DeepEqual(first, wantFirst) {
			serverErrors <- fmt.Errorf("initial packet = %#v, want %#v", first, wantFirst)
			return
		}

		if err := writeServerPacket(server, remote, packet{typeID: typeChallenge, data: []byte("salt")}); err != nil {
			serverErrors <- err
			return
		}
		_, authentication, err := readServerPacket(server)
		if err != nil {
			serverErrors <- err
			return
		}
		expected := sha256.Sum256([]byte("saltsecret"))
		wantAuthentication := packet{typeID: typeAuthentication, number: 1, data: expected[:]}
		if !reflect.DeepEqual(authentication, wantAuthentication) {
			serverErrors <- fmt.Errorf("authentication packet = %#v, want %#v", authentication, wantAuthentication)
			return
		}
		if err := writeServerPacket(server, remote, packet{typeID: typeKeepAlive}); err != nil {
			serverErrors <- err
			return
		}

		_, outgoing, err := readServerPacket(server)
		if err != nil {
			serverErrors <- err
			return
		}
		message, err := decodeMessageText(outgoing.data)
		if err != nil {
			serverErrors <- err
			return
		}
		wantMessage := Message{From: 123456, To: 654321, Text: "reply"}
		wantData, err := encodeMessageText(wantMessage.From, wantMessage.To, wantMessage.Text, false)
		if err != nil {
			serverErrors <- fmt.Errorf("encode expected outgoing SMS: %w", err)
			return
		}
		wantOutgoing := packet{typeID: typeMessageText, number: 2, data: wantData}
		if !reflect.DeepEqual(outgoing, wantOutgoing) || message != wantMessage {
			serverErrors <- fmt.Errorf("outgoing packet = %#v, decoded message = %#v; want packet %#v and message %#v", outgoing, message, wantOutgoing, wantMessage)
			return
		}

		incoming, err := encodeMessageText(654321, 123456, "hello", false)
		if err != nil {
			serverErrors <- err
			return
		}
		if err := writeServerPacket(server, remote, packet{typeID: typeMessageText, data: incoming}); err != nil {
			serverErrors <- err
			return
		}
		_, acknowledgement, err := readServerPacket(server)
		if err != nil {
			serverErrors <- err
			return
		}
		ackSource, ackDestination, ackStatus, err := decodeMessageStatus(acknowledgement.data)
		if err != nil {
			serverErrors <- err
			return
		}
		wantAck := packet{typeID: typeMessageStatus, number: 3, data: encodeMessageStatus(654321, 123456, messageStatusSuccess)}
		if !reflect.DeepEqual(acknowledgement, wantAck) || ackSource != 654321 || ackDestination != 123456 || ackStatus != messageStatusSuccess {
			serverErrors <- fmt.Errorf("acknowledgement = %#v with decoded fields (%d, %d, %#x), want packet %#v", acknowledgement, ackSource, ackDestination, ackStatus, wantAck)
			return
		}

		_, closing, err := readServerPacket(server)
		if err != nil {
			serverErrors <- err
			return
		}
		wantClose := packet{typeID: typeClose, number: 4}
		if !reflect.DeepEqual(closing, wantClose) {
			serverErrors <- fmt.Errorf("close packet = %#v, want %#v", closing, wantClose)
			return
		}
		serverErrors <- nil
	}()

	client, err := Connect(context.Background(), Config{
		ServerAddress:    server.LocalAddr().String(),
		DMRID:            123456,
		Password:         "secret",
		HandshakeTimeout: time.Second,
	})
	if err != nil {
		t.Fatal(err)
	}
	if client == nil {
		t.Fatal("Connect() returned a nil client and nil error")
	}

	if err := client.Send(context.Background(), 654321, "reply"); err != nil {
		t.Fatal(err)
	}
	message, err := client.Next(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if want := (Message{From: 654321, To: 123456, Text: "hello"}); message != want {
		t.Fatalf("Next() = %#v, want %#v", message, want)
	}
	if err := client.Close(); err != nil {
		t.Fatal(err)
	}
	if err := client.Close(); err != nil {
		t.Fatalf("second Close() = %v, want nil", err)
	}
	if err := <-serverErrors; err != nil {
		t.Fatal(err)
	}
}

func TestGroupSMSIsNotAcknowledged(t *testing.T) {
	server, err := net.ListenUDP("udp", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	defer server.Close()

	noAcknowledgementObserved := make(chan error, 1)
	serverErrors := make(chan error, 1)
	go func() {
		remote, first, err := readServerPacket(server)
		if err != nil {
			serverErrors <- err
			return
		}
		wantVersion := []byte{0x40, 0xe2, 0x01, 0x00, serviceOpenTerminal}
		wantVersion = append(wantVersion, []byte("brandmeister-smsbot")...)
		wantVersion = append(wantVersion, 0)
		wantFirst := packet{typeID: typeKeepAlive, data: wantVersion}
		if !reflect.DeepEqual(first, wantFirst) {
			serverErrors <- fmt.Errorf("initial packet = %#v, want %#v", first, wantFirst)
			return
		}
		if err := writeServerPacket(server, remote, packet{typeID: typeChallenge, data: []byte("salt")}); err != nil {
			serverErrors <- err
			return
		}
		if _, authentication, err := readServerPacket(server); err != nil {
			serverErrors <- err
			return
		} else if digest := sha256.Sum256([]byte("saltsecret")); !reflect.DeepEqual(authentication, (packet{typeID: typeAuthentication, number: 1, data: digest[:]})) {
			serverErrors <- fmt.Errorf("authentication packet = %#v, want type %#x, number 1, SHA-256 digest %x", authentication, typeAuthentication, digest)
			return
		}
		if err := writeServerPacket(server, remote, packet{typeID: typeKeepAlive}); err != nil {
			serverErrors <- err
			return
		}

		incoming, err := encodeMessageText(654321, 123456, "group message", true)
		if err != nil {
			serverErrors <- err
			return
		}
		if err := writeServerPacket(server, remote, packet{typeID: typeMessageText, data: incoming}); err != nil {
			serverErrors <- err
			return
		}
		if err := server.SetReadDeadline(time.Now().Add(150 * time.Millisecond)); err != nil {
			serverErrors <- err
			return
		}
		buffer := make([]byte, 65535)
		if n, _, err := server.ReadFromUDP(buffer); err == nil {
			packet, decodeErr := unmarshalPacket(buffer[:n])
			if decodeErr != nil {
				err = fmt.Errorf("received unexpected datagram of %d bytes: %w", n, decodeErr)
			} else {
				err = fmt.Errorf("client sent unexpected packet while group SMS should not be acknowledged: %#v", packet)
			}
			noAcknowledgementObserved <- err
			serverErrors <- err
			return
		} else if timeoutError, ok := err.(net.Error); !ok || !timeoutError.Timeout() {
			noAcknowledgementObserved <- err
			serverErrors <- err
			return
		}
		noAcknowledgementObserved <- nil

		_, closing, err := readServerPacket(server)
		if err != nil {
			serverErrors <- err
			return
		}
		wantClose := packet{typeID: typeClose, number: 2}
		if !reflect.DeepEqual(closing, wantClose) {
			serverErrors <- fmt.Errorf("close packet = %#v, want %#v", closing, wantClose)
			return
		}
		serverErrors <- nil
	}()

	client, err := Connect(context.Background(), Config{
		ServerAddress:     server.LocalAddr().String(),
		DMRID:             123456,
		Password:          "secret",
		KeepAliveInterval: time.Hour,
		HandshakeTimeout:  time.Second,
	})
	if err != nil {
		t.Fatal(err)
	}
	if client == nil {
		t.Fatal("Connect() returned a nil client and nil error")
	}
	defer client.Close()

	message, err := client.Next(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if want := (Message{From: 654321, To: 123456, Text: "group message", Group: true}); message != want {
		t.Fatalf("Next() = %#v, want %#v", message, want)
	}
	select {
	case err := <-noAcknowledgementObserved:
		if err != nil {
			t.Fatal(err)
		}
	case err := <-serverErrors:
		t.Fatal(err)
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting to verify that group SMS was not acknowledged")
	}
	if err := client.Close(); err != nil {
		t.Fatal(err)
	}
	if err := <-serverErrors; err != nil {
		t.Fatal(err)
	}
}

func readServerPacket(conn *net.UDPConn) (*net.UDPAddr, packet, error) {
	if err := conn.SetReadDeadline(time.Now().Add(2 * time.Second)); err != nil {
		return nil, packet{}, err
	}
	buffer := make([]byte, 65535)
	n, remote, err := conn.ReadFromUDP(buffer)
	if err != nil {
		return nil, packet{}, err
	}
	p, err := unmarshalPacket(buffer[:n])
	return remote, p, err
}

func writeServerPacket(conn *net.UDPConn, remote *net.UDPAddr, p packet) error {
	wire, err := marshalPacket(p)
	if err != nil {
		return err
	}
	_, err = conn.WriteToUDP(wire, remote)
	return err
}
