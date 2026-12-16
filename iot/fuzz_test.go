package iot

import (
	"bufio"
	"bytes"
	"testing"
)

func FuzzDecodeCBOR(f *testing.F) {
	f.Add([]byte{0xa1, 0x61, 'a', 0x01})
	f.Add([]byte{0x9f, 0x01, 0x02, 0xff})
	f.Add([]byte{0x5f, 0x42, 0x01, 0x02, 0xff})
	f.Add([]byte{0xfb, 0x3f, 0xf0, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00})
	f.Add([]byte{0x1b, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff})
	f.Add([]byte{})

	f.Fuzz(func(_ *testing.T, data []byte) {
		_, _ = UnmarshalCBOR(data)
	})
}

func FuzzUnmarshalCoAP(f *testing.F) {
	f.Add([]byte{0x40, 0x01, 0x12, 0x34})
	f.Add([]byte{0x44, 0x01, 0x00, 0x01, 0xaa, 0xbb, 0xcc, 0xdd, 0xb4, 't', 'e', 's', 't', 0xff, 'h', 'i'})
	f.Add([]byte{0x40, 0x01, 0x00, 0x01, 0xdd, 0xff})
	f.Add([]byte{})

	f.Fuzz(func(_ *testing.T, data []byte) {
		_, _ = UnmarshalCoAP(data)
	})
}

func FuzzDecodeMQTT(f *testing.F) {
	f.Add([]byte{0x30, 0x05, 0x00, 0x01, 'a', 'b', 'c'})
	f.Add([]byte{0x10, 0x0c, 0x00, 0x04, 'M', 'Q', 'T', 'T', 0x04, 0x02, 0x00, 0x3c, 0x00, 0x00})
	f.Add([]byte{0x82, 0xff, 0xff, 0xff, 0xff, 0xff})
	f.Add([]byte{})

	f.Fuzz(func(_ *testing.T, data []byte) {
		_, _, _, _ = readMQTTPacket(bytes.NewReader(data))
		_, _, _ = readMQTTString(data)
		_, _, _ = readMQTTBytes(data)
	})
}

func FuzzWSFrame(f *testing.F) {
	f.Add([]byte{0x81, 0x05, 'h', 'e', 'l', 'l', 'o'})
	f.Add([]byte{0x82, 0x84, 0x11, 0x22, 0x33, 0x44, 0x70, 0x47, 0x5f, 0x28})
	f.Add([]byte{0x81, 0x7e, 0x00, 0x02, 'a', 'b'})
	f.Add([]byte{0x81, 0x7f, 0x7f, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff})
	f.Add([]byte{})

	f.Fuzz(func(_ *testing.T, data []byte) {
		wc := newWSConn(nil, bufio.NewReader(bytes.NewReader(data)), false)
		_, _, _ = wc.readFrame()
	})
}

func TestMalformedPacketsNoPanic(t *testing.T) {
	corrupted := [][]byte{
		nil,
		{},
		{0x00},
		{0xff, 0xff, 0xff, 0xff},
		{0x1b, 0xff, 0xff},                                           // truncated CBOR uint64
		{0x9f, 0x01, 0x02},                                           // unterminated CBOR indefinite array
		{0xa1, 0x61, 'a'},                                            // truncated CBOR map value
		{0x4f, 0x01, 0x00, 0x01},                                     // CoAP invalid token length 15
		{0x40, 0x01, 0x00, 0x01, 0xee, 0x00},                         // CoAP invalid extended option 14 truncated
		{0x30, 0xff, 0xff, 0xff, 0xff, 0x00},                         // MQTT malformed remaining length
		{0x81, 0x7f, 0x7f, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff}, // WS oversized frame (>16MB)
		{0x81, 0x85, 0x01, 0x02},                                     // WS truncated mask
	}

	for i, pkt := range corrupted {
		_, _ = UnmarshalCBOR(pkt)
		_, _ = UnmarshalCoAP(pkt)
		_, _, _, _ = readMQTTPacket(bytes.NewReader(pkt))
		_, _, _ = readMQTTString(pkt)
		_, _, _ = readMQTTBytes(pkt)
		wc := newWSConn(nil, bufio.NewReader(bytes.NewReader(pkt)), false)
		_, _, _ = wc.readFrame()
		_ = i
	}
}
