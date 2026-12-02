package odmrtp

import (
	"encoding/binary"
	"reflect"
	"strings"
	"testing"
)

func TestPacketRoundTrip(t *testing.T) {
	want := packet{
		typeID: typeMessageText,
		flags:  1,
		number: 42,
		data:   []byte("payload"),
	}
	wire, err := marshalPacket(want)
	if err != nil {
		t.Fatal(err)
	}
	got, err := unmarshalPacket(wire)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("unmarshalPacket() = %#v, want %#v", got, want)
	}
}

func TestUnmarshalPacketRejectsMalformedInput(t *testing.T) {
	valid, err := marshalPacket(packet{typeID: typeKeepAlive})
	if err != nil {
		t.Fatal(err)
	}
	tests := []struct {
		name string
		data []byte
		want string
	}{
		{name: "short header", data: valid[:headerSize-1], want: "ODMRTP packet too short: 17 bytes"},
		{name: "bad signature", data: append([]byte("INVALID!"), valid[8:]...), want: "invalid ODMRTP protocol signature"},
		{name: "declared length too long", data: append(append([]byte(nil), valid...), 1), want: "invalid ODMRTP payload length: header says 0, packet has 1"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			got, err := unmarshalPacket(test.data)
			if !reflect.DeepEqual(got, packet{}) {
				t.Errorf("unmarshalPacket() packet = %#v, want zero packet on error", got)
			}
			assertErrorMessage(t, err, test.want)
		})
	}
}

func TestMarshalPacketRejectsOversizePayload(t *testing.T) {
	got, err := marshalPacket(packet{data: make([]byte, 1<<16)})
	if got != nil {
		t.Fatalf("marshalPacket() bytes = %d, want nil on error", len(got))
	}
	assertErrorMessage(t, err, "ODMRTP payload too large: 65536 bytes")
}

func TestDecodeMessageText(t *testing.T) {
	data, err := encodeMessageText(123456, 654321, "hello 🌍", true)
	if err != nil {
		t.Fatal(err)
	}
	got, err := decodeMessageText(data)
	if err != nil {
		t.Fatal(err)
	}
	want := Message{From: 123456, To: 654321, Text: "hello 🌍", Group: true}
	if got != want {
		t.Fatalf("decodeMessageText() = %#v, want %#v", got, want)
	}
}

func TestEncodeMessageTextWireFormat(t *testing.T) {
	tests := []struct {
		name  string
		from  uint32
		to    uint32
		text  string
		group bool
		want  []byte
	}{
		{
			name: "private ASCII",
			from: 123456,
			to:   654321,
			text: "OK",
			want: []byte{0, 0, 0, 0, 0x40, 0xe2, 0x01, 0, 0xf1, 0xfb, 0x09, 0, 0, 0, 4, 0, 'O', 0, 'K', 0},
		},
		{
			name:  "group Unicode",
			from:  123456,
			to:    654321,
			text:  "hello 🌍",
			group: true,
			want:  []byte{0, 0, 0, 0, 0x40, 0xe2, 0x01, 0, 0xf1, 0xfb, 0x09, 0, 0, 0x80, 16, 0, 'h', 0, 'e', 0, 'l', 0, 'l', 0, 'o', 0, ' ', 0, 0x3c, 0xd8, 0x0d, 0xdf},
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			got, err := encodeMessageText(test.from, test.to, test.text, test.group)
			if err != nil {
				t.Fatalf("encodeMessageText() error = %v, want nil", err)
			}
			if !reflect.DeepEqual(got, test.want) {
				t.Fatalf("encodeMessageText() bytes = % x, want % x", got, test.want)
			}
			message, err := decodeMessageText(got)
			wantMessage := Message{From: test.from, To: test.to, Text: test.text, Group: test.group}
			if err != nil || message != wantMessage {
				t.Fatalf("decodeMessageText() = (%#v, %v), want (%#v, nil)", message, err, wantMessage)
			}
		})
	}
}

func TestDecodeMessageTextRejectsOddLength(t *testing.T) {
	data := make([]byte, 17)
	binary.LittleEndian.PutUint16(data[14:16], 1)
	got, err := decodeMessageText(data)
	if got != (Message{}) {
		t.Fatalf("decodeMessageText() message = %#v, want zero Message on error", got)
	}
	assertErrorMessage(t, err, "invalid ODMRTP UTF-16 message length: declared 1, payload has 1")
}

func TestDecodeMessageTextRejectsInvalidLengths(t *testing.T) {
	tests := []struct {
		name string
		data []byte
		want string
	}{
		{name: "short header", data: make([]byte, 15), want: "ODMRTP message text payload too short: 15 bytes"},
		{name: "declared length mismatch", data: make([]byte, 18), want: "invalid ODMRTP UTF-16 message length: declared 0, payload has 2"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			got, err := decodeMessageText(test.data)
			if got != (Message{}) {
				t.Errorf("decodeMessageText() message = %#v, want zero Message on error", got)
			}
			assertErrorMessage(t, err, test.want)
		})
	}
}

func TestEncodeMessageTextRejectsInvalidUTF8(t *testing.T) {
	got, err := encodeMessageText(1, 2, string([]byte{0xff}), false)
	if got != nil {
		t.Fatalf("encodeMessageText() payload = %x, want nil on error", got)
	}
	assertErrorMessage(t, err, "message text is not valid UTF-8")
}

func TestEncodeDecodeMessageStatus(t *testing.T) {
	gotData := encodeMessageStatus(123456, 654321, messageStatusSuccess)
	wantData := []byte{0, 0, 0, 0, 0x40, 0xe2, 0x01, 0x00, 0xf1, 0xfb, 0x09, 0x00, messageStatusSuccess}
	if !reflect.DeepEqual(gotData, wantData) {
		t.Fatalf("encoded message status = % x, want % x", gotData, wantData)
	}
	source, destination, status, err := decodeMessageStatus(gotData)
	if err != nil {
		t.Fatal(err)
	}
	if source != 123456 || destination != 654321 || status != messageStatusSuccess {
		t.Fatalf("decoded status = (%d, %d, %#x), want (123456, 654321, %#x)", source, destination, status, messageStatusSuccess)
	}
}

func TestDecodeMessageStatusRejectsShortPayload(t *testing.T) {
	source, destination, status, err := decodeMessageStatus(make([]byte, 12))
	if source != 0 || destination != 0 || status != 0 {
		t.Fatalf("decodeMessageStatus() = (%d, %d, %#x), want zero values on error", source, destination, status)
	}
	assertErrorMessage(t, err, "ODMRTP message status payload too short: 12 bytes")
}

func TestEncodeMessageTextRejectsOversize(t *testing.T) {
	text := strings.Repeat("x", 32768)
	got, err := encodeMessageText(1, 2, text, false)
	if got != nil {
		t.Fatalf("encodeMessageText() payload = %d bytes, want nil on error", len(got))
	}
	assertErrorMessage(t, err, "UTF-16 message too large: 65536 bytes")
}
