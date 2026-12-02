package odmrtp

import (
	"encoding/binary"
	"errors"
	"fmt"
	"unicode/utf16"
	"unicode/utf8"
)

const (
	protocolSign = "REWIND01"
	headerSize   = 18

	// PacketTypeReport is a text report packet from the BrandMeister server.
	PacketTypeReport uint16 = 0x0100
	// PacketTypeFailureCode is a protocol failure packet from BrandMeister.
	PacketTypeFailureCode uint16 = 0x0929

	typeKeepAlive      uint16 = 0x0000
	typeClose          uint16 = 0x0001
	typeChallenge      uint16 = 0x0002
	typeAuthentication uint16 = 0x0003
	typeReport                = PacketTypeReport
	typeFailureCode           = PacketTypeFailureCode
	typeMessageText    uint16 = 0x0a10
	typeMessageStatus  uint16 = 0x0a11

	messageStatusSuccess uint8 = 0x08

	serviceOpenTerminal uint8  = 0x21
	groupDestination    uint16 = 0x8000
)

type packet struct {
	typeID uint16
	flags  uint16
	number uint32
	data   []byte
}

func marshalPacket(p packet) ([]byte, error) {
	if len(p.data) > 0xffff {
		return nil, fmt.Errorf("ODMRTP payload too large: %d bytes", len(p.data))
	}

	data := make([]byte, headerSize+len(p.data))
	copy(data[:8], protocolSign)
	binary.LittleEndian.PutUint16(data[8:10], p.typeID)
	binary.LittleEndian.PutUint16(data[10:12], p.flags)
	binary.LittleEndian.PutUint32(data[12:16], p.number)
	binary.LittleEndian.PutUint16(data[16:18], uint16(len(p.data)))
	copy(data[headerSize:], p.data)
	return data, nil
}

func unmarshalPacket(data []byte) (packet, error) {
	if len(data) < headerSize {
		return packet{}, fmt.Errorf("ODMRTP packet too short: %d bytes", len(data))
	}
	if string(data[:8]) != protocolSign {
		return packet{}, errors.New("invalid ODMRTP protocol signature")
	}

	payloadLength := int(binary.LittleEndian.Uint16(data[16:18]))
	if payloadLength != len(data)-headerSize {
		return packet{}, fmt.Errorf("invalid ODMRTP payload length: header says %d, packet has %d", payloadLength, len(data)-headerSize)
	}

	return packet{
		typeID: binary.LittleEndian.Uint16(data[8:10]),
		flags:  binary.LittleEndian.Uint16(data[10:12]),
		number: binary.LittleEndian.Uint32(data[12:16]),
		data:   append([]byte(nil), data[headerSize:]...),
	}, nil
}

func encodeMessageText(sourceID, destinationID uint32, text string, group bool) ([]byte, error) {
	if !utf8.ValidString(text) {
		return nil, errors.New("message text is not valid UTF-8")
	}
	encoded := utf16.Encode([]rune(text))
	length := len(encoded) * 2
	if length > 0xffff {
		return nil, fmt.Errorf("UTF-16 message too large: %d bytes", length)
	}

	data := make([]byte, 16+length)
	binary.LittleEndian.PutUint32(data[4:8], sourceID)
	binary.LittleEndian.PutUint32(data[8:12], destinationID)
	if group {
		binary.LittleEndian.PutUint16(data[12:14], groupDestination)
	}
	binary.LittleEndian.PutUint16(data[14:16], uint16(length))
	for i, unit := range encoded {
		binary.LittleEndian.PutUint16(data[16+i*2:], unit)
	}
	return data, nil
}

func decodeMessageText(data []byte) (Message, error) {
	if len(data) < 16 {
		return Message{}, fmt.Errorf("ODMRTP message text payload too short: %d bytes", len(data))
	}
	length := int(binary.LittleEndian.Uint16(data[14:16]))
	if length%2 != 0 || len(data) != 16+length {
		return Message{}, fmt.Errorf("invalid ODMRTP UTF-16 message length: declared %d, payload has %d", length, len(data)-16)
	}

	units := make([]uint16, length/2)
	for i := range units {
		units[i] = binary.LittleEndian.Uint16(data[16+i*2:])
	}
	return Message{
		From:  binary.LittleEndian.Uint32(data[4:8]),
		To:    binary.LittleEndian.Uint32(data[8:12]),
		Text:  string(utf16.Decode(units)),
		Group: binary.LittleEndian.Uint16(data[12:14])&groupDestination != 0,
	}, nil
}

func decodeMessageStatus(data []byte) (sourceID, destinationID uint32, status uint8, err error) {
	if len(data) < 13 {
		return 0, 0, 0, fmt.Errorf("ODMRTP message status payload too short: %d bytes", len(data))
	}
	return binary.LittleEndian.Uint32(data[4:8]),
		binary.LittleEndian.Uint32(data[8:12]), data[12], nil
}

func encodeMessageStatus(sourceID, destinationID uint32, status uint8) []byte {
	data := make([]byte, 13)
	binary.LittleEndian.PutUint32(data[4:8], sourceID)
	binary.LittleEndian.PutUint32(data[8:12], destinationID)
	data[12] = status
	return data
}
