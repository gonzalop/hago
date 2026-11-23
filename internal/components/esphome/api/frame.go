package api

import (
	"bufio"
	"encoding/binary"
	"fmt"
	"io"
	"net"
)

const (
	plaintextPreamble = 0x00
	noisePreamble     = 0x01

	maxPlaintextFrameSize = 65535
	maxVaruintBytes       = 4
)

// Framer reads and writes framed ESPHome Native API packets.
type Framer interface {
	ReadPacket() (msgType uint16, payload []byte, err error)
	WritePacket(msgType uint16, payload []byte) error
	Close() error
}

type framer = Framer

type plaintextFramer struct {
	conn net.Conn
	r    *bufio.Reader
}

func newPlaintextFramer(conn net.Conn) *plaintextFramer {
	return &plaintextFramer{
		conn: conn,
		r:    bufio.NewReaderSize(conn, 4096),
	}
}

func (f *plaintextFramer) Close() error {
	return f.conn.Close()
}

func (f *plaintextFramer) ReadPacket() (uint16, []byte, error) {
	preamble, err := readVaruint(f.r)
	if err != nil {
		return 0, nil, err
	}
	if preamble != plaintextPreamble {
		if preamble == noisePreamble {
			return 0, nil, ErrRequiresEncryption
		}
		return 0, nil, fmt.Errorf("esphome/api: invalid plaintext preamble 0x%02x", preamble)
	}

	length, err := readVaruint(f.r)
	if err != nil {
		return 0, nil, err
	}
	if length > maxPlaintextFrameSize {
		return 0, nil, fmt.Errorf("esphome/api: frame length %d exceeds %d", length, maxPlaintextFrameSize)
	}

	msgType, err := readVaruint(f.r)
	if err != nil {
		return 0, nil, err
	}
	if msgType > 0xFFFF {
		return 0, nil, fmt.Errorf("esphome/api: message type %d out of uint16 range", msgType)
	}

	if length == 0 {
		return uint16(msgType), nil, nil
	}
	payload := make([]byte, length)
	if _, err := io.ReadFull(f.r, payload); err != nil {
		return 0, nil, err
	}
	return uint16(msgType), payload, nil
}

func (f *plaintextFramer) WritePacket(msgType uint16, payload []byte) error {
	if len(payload) > maxPlaintextFrameSize {
		return fmt.Errorf("esphome/api: payload length %d exceeds %d", len(payload), maxPlaintextFrameSize)
	}
	// Preallocate header + payload in one write so the entire packet is sent atomically.
	buf := make([]byte, 0, 1+binary.MaxVarintLen32*2+len(payload))
	buf = append(buf, plaintextPreamble)
	buf = appendVaruint(buf, uint32(len(payload)))
	buf = appendVaruint(buf, uint32(msgType))
	buf = append(buf, payload...)
	_, err := f.conn.Write(buf)
	return err
}

func readVaruint(r *bufio.Reader) (uint32, error) {
	var result uint32
	for i := range maxVaruintBytes {
		b, err := r.ReadByte()
		if err != nil {
			return 0, err
		}
		result |= uint32(b&0x7F) << (7 * i)
		if b&0x80 == 0 {
			return result, nil
		}
	}
	return 0, fmt.Errorf("esphome/api: varuint exceeds %d-byte limit", maxVaruintBytes)
}

func appendVaruint(dst []byte, v uint32) []byte {
	for v >= 0x80 {
		dst = append(dst, byte(v)|0x80)
		v >>= 7
	}
	return append(dst, byte(v))
}
