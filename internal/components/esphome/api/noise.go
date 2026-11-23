package api

import (
	"bytes"
	"crypto/cipher"
	"crypto/ecdh"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"strings"

	"golang.org/x/crypto/chacha20poly1305"
	"golang.org/x/crypto/hkdf"
)

const (
	noiseProtocolName = "Noise_NNpsk0_25519_ChaChaPoly_SHA256"
	noisePrologue     = "NoiseAPIInit\x00\x00"
	noiseChosenProto  = 0x01
	noiseMaxFrameSize = 65535
)

var noiseHelloBytes = []byte{noisePreamble, 0x00, 0x00}

// DecodeNoisePSK decodes a base64-encoded 32-byte ESPHome Noise PSK.
func DecodeNoisePSK(psk string) ([32]byte, error) {
	var out [32]byte
	// Strip ASCII whitespace to match Python binascii.a2b_base64 tolerance.
	cleaned := strings.Map(func(r rune) rune {
		if r == ' ' || r == '\t' || r == '\r' || r == '\n' {
			return -1
		}
		return r
	}, psk)
	raw, err := base64.StdEncoding.DecodeString(cleaned)
	if err != nil {
		return out, fmt.Errorf("%w: malformed base64 PSK", ErrInvalidPSK)
	}
	if len(raw) != 32 {
		return out, fmt.Errorf("%w: expected 32 bytes, got %d", ErrInvalidPSK, len(raw))
	}
	copy(out[:], raw)
	return out, nil
}

type noiseCipherState struct {
	aead cipher.AEAD
	n    uint64
}

func newNoiseCipherState(key []byte) (*noiseCipherState, error) {
	aead, err := chacha20poly1305.New(key)
	if err != nil {
		return nil, err
	}
	return &noiseCipherState{aead: aead}, nil
}

func (c *noiseCipherState) nonce() []byte {
	var n [chacha20poly1305.NonceSize]byte
	binary.LittleEndian.PutUint64(n[4:], c.n)
	return n[:]
}

func (c *noiseCipherState) encrypt(ad, plaintext []byte) []byte {
	ct := c.aead.Seal(nil, c.nonce(), plaintext, ad)
	c.n++
	return ct
}

func (c *noiseCipherState) decrypt(ad, ciphertext []byte) ([]byte, error) {
	pt, err := c.aead.Open(nil, c.nonce(), ciphertext, ad)
	if err != nil {
		return nil, err
	}
	c.n++
	return pt, nil
}

type noiseSymmetricState struct {
	h      [32]byte
	ck     [32]byte
	cipher *noiseCipherState
}

func newNoiseSymmetricState() *noiseSymmetricState {
	// len(noiseProtocolName) == 36 > 32, so Noise initializes h = SHA256(protocolName).
	h := sha256.Sum256([]byte(noiseProtocolName))
	s := &noiseSymmetricState{h: h, ck: h}
	s.mixHash([]byte(noisePrologue))
	return s
}

func (s *noiseSymmetricState) mixHash(data []byte) {
	sum := sha256.New()
	sum.Write(s.h[:])
	sum.Write(data)
	copy(s.h[:], sum.Sum(nil))
}

func (s *noiseSymmetricState) mixKey(ikm []byte) error {
	r := hkdf.New(sha256.New, ikm, s.ck[:], nil)
	var out [64]byte
	if _, err := io.ReadFull(r, out[:]); err != nil {
		return err
	}
	copy(s.ck[:], out[:32])
	cs, err := newNoiseCipherState(out[32:64])
	if err != nil {
		return err
	}
	s.cipher = cs
	return nil
}

func (s *noiseSymmetricState) mixKeyAndHash(ikm []byte) error {
	r := hkdf.New(sha256.New, ikm, s.ck[:], nil)
	var out [96]byte
	if _, err := io.ReadFull(r, out[:]); err != nil {
		return err
	}
	copy(s.ck[:], out[:32])
	s.mixHash(out[32:64])
	cs, err := newNoiseCipherState(out[64:96])
	if err != nil {
		return err
	}
	s.cipher = cs
	return nil
}

func (s *noiseSymmetricState) encryptAndHash(plaintext []byte) []byte {
	ct := s.cipher.encrypt(s.h[:], plaintext)
	s.mixHash(ct)
	return ct
}

func (s *noiseSymmetricState) decryptAndHash(ciphertext []byte) ([]byte, error) {
	pt, err := s.cipher.decrypt(s.h[:], ciphertext)
	if err != nil {
		return nil, err
	}
	s.mixHash(ciphertext)
	return pt, nil
}

func (s *noiseSymmetricState) split() (c1, c2 *noiseCipherState, err error) {
	r := hkdf.New(sha256.New, nil, s.ck[:], nil)
	var out [64]byte
	if _, err := io.ReadFull(r, out[:]); err != nil {
		return nil, nil, err
	}
	c1, err = newNoiseCipherState(out[:32])
	if err != nil {
		return nil, nil, err
	}
	c2, err = newNoiseCipherState(out[32:64])
	if err != nil {
		return nil, nil, err
	}
	return c1, c2, nil
}

type noiseFramer struct {
	conn       net.Conn
	enc        *noiseCipherState
	dec        *noiseCipherState
	serverName string
	serverMAC  string
}

func dialNoiseClient(conn net.Conn, psk [32]byte, expectedName, expectedMAC string) (*noiseFramer, error) {
	sym := newNoiseSymmetricState()
	if err := sym.mixKeyAndHash(psk[:]); err != nil {
		return nil, err
	}
	ePriv, err := ecdh.X25519().GenerateKey(rand.Reader)
	if err != nil {
		return nil, err
	}
	ePub := ePriv.PublicKey().Bytes()
	sym.mixHash(ePub)
	if err := sym.mixKey(ePub); err != nil {
		return nil, err
	}
	tag := sym.encryptAndHash(nil)

	m1 := make([]byte, 0, len(ePub)+len(tag))
	m1 = append(m1, ePub...)
	m1 = append(m1, tag...)

	// Send NOISE_HELLO + ClientHello handshake frame in one write.
	frameBodyLen := 1 + len(m1)
	wire := make([]byte, 0, len(noiseHelloBytes)+3+frameBodyLen)
	wire = append(wire, noiseHelloBytes...)
	wire = append(wire, noisePreamble, byte(frameBodyLen>>8), byte(frameBodyLen))
	wire = append(wire, 0x00)
	wire = append(wire, m1...)
	if _, err := conn.Write(wire); err != nil {
		return nil, err
	}

	serverHello, err := readNoiseRawFrame(conn)
	if err != nil {
		return nil, err
	}
	serverName, serverMAC, err := parseServerHello(serverHello, expectedName, expectedMAC)
	if err != nil {
		return nil, err
	}

	hsResp, err := readNoiseRawFrame(conn)
	if err != nil {
		return nil, err
	}
	if len(hsResp) == 0 {
		return nil, errors.New("esphome/api: empty noise handshake response")
	}
	if hsResp[0] != 0x00 {
		explanation := string(hsResp[1:])
		if explanation == "Handshake MAC failure" {
			return nil, &InvalidPSKError{ReceivedName: serverName, ReceivedMAC: serverMAC}
		}
		return nil, fmt.Errorf("esphome/api: noise handshake failed: %s", explanation)
	}
	m2 := hsResp[1:]
	if len(m2) < 32+chacha20poly1305.Overhead {
		return nil, fmt.Errorf("esphome/api: noise handshake message too short (%d bytes)", len(m2))
	}
	rePub, err := ecdh.X25519().NewPublicKey(m2[:32])
	if err != nil {
		return nil, fmt.Errorf("esphome/api: invalid server ephemeral key: %w", err)
	}
	sym.mixHash(m2[:32])
	if err := sym.mixKey(m2[:32]); err != nil {
		return nil, err
	}
	ee, err := ePriv.ECDH(rePub)
	if err != nil {
		return nil, err
	}
	if err := sym.mixKey(ee); err != nil {
		return nil, err
	}
	if _, err := sym.decryptAndHash(m2[32:]); err != nil {
		return nil, &InvalidPSKError{ReceivedName: serverName, ReceivedMAC: serverMAC, Cause: err}
	}

	enc, dec, err := sym.split()
	if err != nil {
		return nil, err
	}
	return &noiseFramer{
		conn:       conn,
		enc:        enc,
		dec:        dec,
		serverName: serverName,
		serverMAC:  serverMAC,
	}, nil
}

func parseServerHello(hello []byte, expectedName, expectedMAC string) (serverName, serverMAC string, err error) {
	if len(hello) == 0 {
		return "", "", errors.New("esphome/api: empty ServerHello")
	}
	if hello[0] != noiseChosenProto {
		return "", "", fmt.Errorf("esphome/api: unsupported noise protocol 0x%02x", hello[0])
	}
	rest := hello[1:]
	if idx := bytes.IndexByte(rest, 0x00); idx != -1 {
		serverName = string(rest[:idx])
		if expectedName != "" && serverName != expectedName {
			return "", "", &BadIdentityError{Err: ErrBadName, Expected: expectedName, Got: serverName}
		}
		rest = rest[idx+1:]
		if macIdx := bytes.IndexByte(rest, 0x00); macIdx != -1 {
			serverMAC = string(rest[:macIdx])
			if expectedMAC != "" && normalizeNoiseMAC(serverMAC) != normalizeNoiseMAC(expectedMAC) {
				return "", "", &BadIdentityError{Err: ErrBadMAC, Expected: expectedMAC, Got: serverMAC}
			}
		}
	}
	return serverName, serverMAC, nil
}

func normalizeNoiseMAC(s string) string {
	s = strings.ReplaceAll(s, ":", "")
	s = strings.ReplaceAll(s, "-", "")
	return strings.ToLower(s)
}

func readNoiseRawFrame(r io.Reader) ([]byte, error) {
	var hdr [3]byte
	if _, err := io.ReadFull(r, hdr[:]); err != nil {
		return nil, err
	}
	if hdr[0] != noisePreamble {
		if hdr[0] == plaintextPreamble {
			return nil, ErrPlaintextDevice
		}
		return nil, fmt.Errorf("esphome/api: invalid noise marker byte 0x%02x", hdr[0])
	}
	length := int(hdr[1])<<8 | int(hdr[2])
	if length == 0 {
		return nil, nil
	}
	buf := make([]byte, length)
	if _, err := io.ReadFull(r, buf); err != nil {
		return nil, err
	}
	return buf, nil
}

func writeNoiseRawFrame(w io.Writer, body []byte) error {
	if len(body) > noiseMaxFrameSize {
		return fmt.Errorf("esphome/api: noise frame length %d exceeds %d", len(body), noiseMaxFrameSize)
	}
	buf := make([]byte, 3+len(body))
	buf[0] = noisePreamble
	buf[1] = byte(len(body) >> 8)
	buf[2] = byte(len(body))
	copy(buf[3:], body)
	_, err := w.Write(buf)
	return err
}

func (f *noiseFramer) Close() error {
	return f.conn.Close()
}

func (f *noiseFramer) ReadPacket() (uint16, []byte, error) {
	frame, err := readNoiseRawFrame(f.conn)
	if err != nil {
		return 0, nil, err
	}
	plain, err := f.dec.decrypt(nil, frame)
	if err != nil {
		return 0, nil, fmt.Errorf("esphome/api: decrypt frame: %w", err)
	}
	if len(plain) < 4 {
		return 0, nil, fmt.Errorf("esphome/api: decrypted frame too short (%d bytes)", len(plain))
	}
	msgType := uint16(plain[0])<<8 | uint16(plain[1])
	return msgType, plain[4:], nil
}

func (f *noiseFramer) WritePacket(msgType uint16, payload []byte) error {
	if len(payload)+4+chacha20poly1305.Overhead > noiseMaxFrameSize {
		return fmt.Errorf("esphome/api: payload length %d exceeds noise frame limit", len(payload))
	}
	plain := make([]byte, 4+len(payload))
	plain[0] = byte(msgType >> 8)
	plain[1] = byte(msgType)
	plain[2] = byte(len(payload) >> 8)
	plain[3] = byte(len(payload))
	copy(plain[4:], payload)
	encrypted := f.enc.encrypt(nil, plain)
	return writeNoiseRawFrame(f.conn, encrypted)
}

// acceptNoiseServer performs the responder side of the ESPHome Noise handshake.
// Used by the in-process fake device server and tests.
func acceptNoiseServer(conn net.Conn, psk [32]byte, serverName, serverMAC string) (*noiseFramer, error) {
	hello, err := readNoiseRawFrame(conn)
	if err != nil {
		return nil, err
	}
	if len(hello) != 0 {
		return nil, fmt.Errorf("esphome/api: expected empty NOISE_HELLO, got %d bytes", len(hello))
	}
	hsReq, err := readNoiseRawFrame(conn)
	if err != nil {
		return nil, err
	}
	if len(hsReq) < 1+32+chacha20poly1305.Overhead || hsReq[0] != 0x00 {
		return nil, errors.New("esphome/api: invalid client noise handshake")
	}

	// Send ServerHello: 0x01 + name\0 + mac\0
	var serverHello bytes.Buffer
	serverHello.WriteByte(noiseChosenProto)
	if serverName != "" {
		serverHello.WriteString(serverName)
		serverHello.WriteByte(0x00)
		if serverMAC != "" {
			serverHello.WriteString(serverMAC)
			serverHello.WriteByte(0x00)
		}
	}
	if err := writeNoiseRawFrame(conn, serverHello.Bytes()); err != nil {
		return nil, err
	}

	sym := newNoiseSymmetricState()
	if err := sym.mixKeyAndHash(psk[:]); err != nil {
		return nil, err
	}
	m1 := hsReq[1:]
	rePub, err := ecdh.X25519().NewPublicKey(m1[:32])
	if err != nil {
		return nil, err
	}
	sym.mixHash(m1[:32])
	if err := sym.mixKey(m1[:32]); err != nil {
		return nil, err
	}
	if _, err := sym.decryptAndHash(m1[32:]); err != nil {
		_ = writeNoiseRawFrame(conn, append([]byte{0x01}, "Handshake MAC failure"...))
		return nil, ErrInvalidPSK
	}

	ePriv, err := ecdh.X25519().GenerateKey(rand.Reader)
	if err != nil {
		return nil, err
	}
	ePub := ePriv.PublicKey().Bytes()
	sym.mixHash(ePub)
	if err := sym.mixKey(ePub); err != nil {
		return nil, err
	}
	ee, err := ePriv.ECDH(rePub)
	if err != nil {
		return nil, err
	}
	if err := sym.mixKey(ee); err != nil {
		return nil, err
	}
	tag := sym.encryptAndHash(nil)

	resp := make([]byte, 0, 1+len(ePub)+len(tag))
	resp = append(resp, 0x00)
	resp = append(resp, ePub...)
	resp = append(resp, tag...)
	if err := writeNoiseRawFrame(conn, resp); err != nil {
		return nil, err
	}

	dec, enc, err := sym.split()
	if err != nil {
		return nil, err
	}
	return &noiseFramer{
		conn:       conn,
		enc:        enc,
		dec:        dec,
		serverName: serverName,
		serverMAC:  serverMAC,
	}, nil
}

// AcceptServerFramer establishes the server side of a plaintext or Noise
// ESPHome Native API connection for fake devices and end-to-end tests.
func AcceptServerFramer(conn net.Conn, noisePSK, serverName, serverMAC string) (Framer, error) {
	if noisePSK == "" {
		return newPlaintextFramer(conn), nil
	}
	psk, err := DecodeNoisePSK(noisePSK)
	if err != nil {
		return nil, err
	}
	nf, err := acceptNoiseServer(conn, psk, serverName, serverMAC)
	if err != nil {
		if errors.Is(err, ErrPlaintextDevice) {
			_, _ = conn.Write(noiseHelloBytes)
		}
		return nil, err
	}
	return nf, nil
}

// ReplyRequiresEncryption sends the plaintext mismatch frame when a plaintext
// server receives a Noise preamble.
func ReplyRequiresEncryption(conn net.Conn) {
	_, _ = conn.Write([]byte{plaintextPreamble, 0x00, 0x00})
}
