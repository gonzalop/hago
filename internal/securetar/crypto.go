// Package securetar implements Home Assistant's SecureTar archive and encryption
// formats (versions 1, 2, and 3) compatible with the Python securetar library.
package securetar

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"math/bits"

	"golang.org/x/crypto/argon2"
	"golang.org/x/crypto/chacha20"
)

const (
	// DefaultVersion is the default SecureTar encryption version written by HA.
	DefaultVersion = 3

	// Magic is the SecureTar v2/v3 file header magic.
	Magic = "SecureTar"
)

// SecureTar header byte sizes for versions 1, 2, and 3.
const (
	HeaderSizeV1 = 16
	HeaderSizeV2 = 48
	HeaderSizeV3 = 136
)

// SecureTar v3 cryptographic constants matching upstream securetar 2026.x.
const (
	V3ChunkSize    = 1024 * 1024 // 1 MiB
	V3ABytes       = 17          // 1 byte encrypted tag + 16 byte Poly1305 MAC
	V3KeySize      = 32
	V3SaltSize     = 16
	V3HeaderSize   = 24
	v3KDFOpsLimit  = 8
	v3KDFMemKiB    = 16 * 1024 // 16 MiB
	v3Person       = "SecureTarv3"
	tarRecordSize  = 10240 // tarfile.RECORDSIZE in Python
	tarBlockSize   = 512
	defaultBufSize = 10240

	tagMessage byte = 0x00
	tagRekey   byte = 0x02
	tagFinal   byte = 0x03
)

var (
	// ErrInvalidPassword indicates the supplied password failed validation or
	// decryption authentication.
	ErrInvalidPassword = errors.New("securetar: invalid password")
	// ErrRead indicates corrupt, truncated, or invalid SecureTar stream data.
	ErrRead = errors.New("securetar: read error")
	// ErrUnsupportedVersion indicates an unsupported SecureTar format version.
	ErrUnsupportedVersion = errors.New("securetar: unsupported version")
)

var (
	gzipMagic = []byte{0x1f, 0x8b, 0x08}
	tarMagic  = []byte("ustar")
)

// Header represents the binary SecureTar prefix preceding an encrypted inner tar.
type Header struct {
	Version       int
	PlaintextSize uint64
	HasPlainSize  bool
	CipherInit    []byte
}

// ParseHeader reads and parses a SecureTar v1, v2, or v3 header from r.
func ParseHeader(r io.Reader) (*Header, error) {
	var fileID [16]byte
	if _, err := io.ReadFull(r, fileID[:]); err != nil {
		return nil, fmt.Errorf("%w: reading header: %w", ErrRead, err)
	}
	if string(fileID[:9]) != Magic {
		// v1 legacy header: 16 bytes AES salt, no magic or plaintext size.
		initBytes := make([]byte, HeaderSizeV1)
		copy(initBytes, fileID[:])
		return &Header{
			Version:    1,
			CipherInit: initBytes,
		}, nil
	}
	ver := int(fileID[9])
	if ver != 2 && ver != 3 {
		return nil, fmt.Errorf("%w: %d", ErrUnsupportedVersion, ver)
	}
	for _, b := range fileID[10:16] {
		if b != 0 {
			return nil, fmt.Errorf("%w: invalid reserved bytes in header", ErrRead)
		}
	}
	var meta [16]byte
	if _, err := io.ReadFull(r, meta[:]); err != nil {
		return nil, fmt.Errorf("%w: reading metadata: %w", ErrRead, err)
	}
	plainSize := binary.BigEndian.Uint64(meta[:8])

	initLen := HeaderSizeV2 - 32
	if ver == 3 {
		initLen = HeaderSizeV3 - 32
	}
	cipherInit := make([]byte, initLen)
	if _, err := io.ReadFull(r, cipherInit); err != nil {
		return nil, fmt.Errorf("%w: reading cipher init: %w", ErrRead, err)
	}
	return &Header{
		Version:       ver,
		PlaintextSize: plainSize,
		HasPlainSize:  true,
		CipherInit:    cipherInit,
	}, nil
}

// Marshal encodes a SecureTar v2 or v3 header.
func (h *Header) Marshal() ([]byte, error) {
	if h.Version != 2 && h.Version != 3 {
		return nil, fmt.Errorf("%w: %d", ErrUnsupportedVersion, h.Version)
	}
	if !h.HasPlainSize {
		return nil, fmt.Errorf("%w: plaintext size is required", ErrRead)
	}
	wantInit := 16
	if h.Version == 3 {
		wantInit = 104
	}
	if len(h.CipherInit) != wantInit {
		return nil, fmt.Errorf("%w: invalid cipher init length %d", ErrRead, len(h.CipherInit))
	}
	out := make([]byte, 32+wantInit)
	copy(out[:9], Magic)
	out[9] = byte(h.Version)
	binary.BigEndian.PutUint64(out[16:24], h.PlaintextSize)
	copy(out[32:], h.CipherInit)
	return out, nil
}

// HeaderSize returns the encoded byte length of this header.
func (h *Header) HeaderSize() int {
	switch h.Version {
	case 1:
		return HeaderSizeV1
	case 2:
		return HeaderSizeV2
	case 3:
		return HeaderSizeV3
	default:
		return 0
	}
}

// CiphertextSize returns the encrypted body size (excluding header) for a v2 or v3
// entry of plaintextSize bytes.
func CiphertextSize(plaintextSize uint64, version int) uint64 {
	if version == 2 {
		rem := plaintextSize % aes.BlockSize
		return plaintextSize + aes.BlockSize - rem
	}
	return plaintextSize + secretstreamOverhead(plaintextSize)
}

func secretstreamOverhead(plaintextSize uint64) uint64 {
	chunks := (plaintextSize + V3ChunkSize - 1) / V3ChunkSize
	if chunks == 0 {
		chunks = 1
	}
	return chunks * V3ABytes
}

// MaxArchiveCiphertextSize matches upstream get_archive_max_ciphertext_size.
func MaxArchiveCiphertextSize(plaintextSize uint64, version, innerFiles int) (uint64, error) {
	if version != 2 && version != 3 {
		return 0, fmt.Errorf("%w: %d", ErrUnsupportedVersion, version)
	}
	if innerFiles == 0 {
		return plaintextSize, nil
	}
	if version == 2 {
		return plaintextSize + uint64(innerFiles)*tarRecordSize, nil
	}
	overhead := secretstreamOverhead(plaintextSize)
	numRecords := (overhead + tarRecordSize - 1) / tarRecordSize
	return plaintextSize + (uint64(innerFiles)+numRecords)*tarRecordSize, nil
}

func isValidTarOrGzipHeader(b []byte) bool {
	if len(b) >= len(gzipMagic) && bytes.Equal(b[:len(gzipMagic)], gzipMagic) {
		return true
	}
	const tarMagicOffset = 257
	return len(b) >= tarMagicOffset+len(tarMagic) &&
		bytes.Equal(b[tarMagicOffset:tarMagicOffset+len(tarMagic)], tarMagic)
}

// --- Key Derivation ---

func v2RootKey(password string) []byte {
	key := []byte(password)
	for range 100 {
		sum := sha256.Sum256(key)
		key = sum[:]
	}
	return key[:aes.BlockSize]
}

func v2IV(rootKey, salt []byte) []byte {
	tmp := make([]byte, len(rootKey)+len(salt))
	copy(tmp, rootKey)
	copy(tmp[len(rootKey):], salt)
	for range 100 {
		sum := sha256.Sum256(tmp)
		tmp = sum[:]
	}
	return tmp[:aes.BlockSize]
}

// RootKeyContext caches derived root credentials across multiple inner entries
// within a single SecureTar archive, matching SecureTarRootKeyContext.
type RootKeyContext struct {
	password string

	v2Key []byte

	v3Ready          bool
	v3RootKey        [V3KeySize]byte
	v3RootSalt       [V3SaltSize]byte
	v3ValidationSalt [V3SaltSize]byte
	v3ValidationKey  [V3KeySize]byte
}

// NewRootKeyContext returns a key context for password.
func NewRootKeyContext(password string) *RootKeyContext {
	return &RootKeyContext{password: password}
}

func (c *RootKeyContext) ensureV2Key() []byte {
	if c.v2Key == nil {
		c.v2Key = v2RootKey(c.password)
	}
	return c.v2Key
}

func (c *RootKeyContext) ensureV3ForWrite() error {
	if c.v3Ready {
		return nil
	}
	if _, err := rand.Read(c.v3RootSalt[:]); err != nil {
		return err
	}
	if _, err := rand.Read(c.v3ValidationSalt[:]); err != nil {
		return err
	}
	c.v3RootKey, c.v3ValidationKey = deriveV3RootAndValidation(
		c.password, c.v3RootSalt[:], c.v3ValidationSalt[:],
	)
	c.v3Ready = true
	return nil
}

func (c *RootKeyContext) ensureV3FromHeader(cipherInit []byte) error {
	if len(cipherInit) != 104 {
		return fmt.Errorf("%w: invalid v3 cipher init length", ErrRead)
	}
	rootSalt := cipherInit[0:16]
	valSalt := cipherInit[16:32]
	storedValKey := cipherInit[32:64]

	if c.v3Ready && bytes.Equal(c.v3RootSalt[:], rootSalt) && bytes.Equal(c.v3ValidationSalt[:], valSalt) {
		if subtle.ConstantTimeCompare(c.v3ValidationKey[:], storedValKey) != 1 {
			return ErrInvalidPassword
		}
		return nil
	}

	rootKey, valKey := deriveV3RootAndValidation(c.password, rootSalt, valSalt)
	if subtle.ConstantTimeCompare(valKey[:], storedValKey) != 1 {
		return ErrInvalidPassword
	}
	c.v3RootKey = rootKey
	c.v3ValidationKey = valKey
	copy(c.v3RootSalt[:], rootSalt)
	copy(c.v3ValidationSalt[:], valSalt)
	c.v3Ready = true
	return nil
}

func deriveV3RootAndValidation(password string, rootSalt, valSalt []byte) (rootKey, valKey [32]byte) {
	rk := argon2.IDKey([]byte(password), rootSalt, v3KDFOpsLimit, v3KDFMemKiB, 1, V3KeySize)
	copy(rootKey[:], rk)
	valKey = blake2bSaltedEmpty(rootKey[:], valSalt, []byte(v3Person))
	return rootKey, valKey
}

// --- Streams ---

type aesDecryptReader struct {
	src       io.Reader
	cbc       cipher.BlockMode
	remaining int64 // >= 0 when bounded by outer tar member or plaintext/ciphertext size
	bounded   bool
	validated bool
	done      bool
	buf       []byte
	carry     []byte // unaligned partial AES block (at most 15 bytes)
	rawBlock  []byte
}

func newAESDecryptReader(src io.Reader, key, iv []byte, ciphertextSize int64, bounded bool) (*aesDecryptReader, error) {
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	return &aesDecryptReader{
		src:       src,
		cbc:       cipher.NewCBCDecrypter(block, iv),
		remaining: ciphertextSize,
		bounded:   bounded,
		rawBlock:  make([]byte, defaultBufSize),
	}, nil
}

func (r *aesDecryptReader) Read(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	if err := r.fill(len(p)); err != nil {
		return 0, err
	}
	n := copy(p, r.buf)
	r.buf = r.buf[n:]
	if len(r.buf) == 0 && r.done {
		return n, io.EOF
	}
	return n, nil
}

func (r *aesDecryptReader) fill(need int) error {
	if !r.validated {
		// Validate the first 512-byte tar/gzip block before emitting plaintext.
		first := make([]byte, tarBlockSize)
		if r.bounded && r.remaining < int64(len(first)) {
			first = make([]byte, r.remaining)
		}
		n, err := io.ReadFull(r.src, first)
		if err != nil && err != io.EOF && err != io.ErrUnexpectedEOF {
			return err
		}
		if r.bounded {
			r.remaining -= int64(n)
		}
		first = first[:n]
		if len(first)%aes.BlockSize != 0 {
			return fmt.Errorf("%w: truncated AES block", ErrRead)
		}
		if len(first) > 0 {
			r.cbc.CryptBlocks(first, first)
			r.buf = append(r.buf, first...)
		}
		if !isValidTarOrGzipHeader(r.buf) {
			return fmt.Errorf("%w: inner tar is not gzip or tar, wrong key?", ErrRead)
		}
		r.validated = true
	}

	for len(r.buf) < need+aes.BlockSize && !r.done {
		toRead := len(r.rawBlock)
		if r.bounded {
			if r.remaining <= 0 {
				if err := r.stripPadding(); err != nil {
					return err
				}
				r.done = true
				break
			}
			if int64(toRead) > r.remaining {
				toRead = int(r.remaining)
			}
		}
		n, err := r.src.Read(r.rawBlock[:toRead])
		if n > 0 {
			if r.bounded {
				r.remaining -= int64(n)
			}
			chunk := r.rawBlock[:n]
			if len(r.carry) > 0 {
				combined := make([]byte, len(r.carry)+len(chunk))
				copy(combined, r.carry)
				copy(combined[len(r.carry):], chunk)
				r.carry = nil
				chunk = combined
			}
			rem := len(chunk) % aes.BlockSize
			if rem != 0 {
				r.carry = append(r.carry[:0], chunk[len(chunk)-rem:]...)
				chunk = chunk[:len(chunk)-rem]
			}
			if len(chunk) > 0 {
				r.cbc.CryptBlocks(chunk, chunk)
				r.buf = append(r.buf, chunk...)
			}
		}
		if r.bounded && r.remaining <= 0 {
			if len(r.carry) != 0 {
				return fmt.Errorf("%w: truncated AES block", ErrRead)
			}
			if err := r.stripPadding(); err != nil {
				return err
			}
			r.done = true
			break
		}
		if err == io.EOF {
			if len(r.carry) != 0 {
				return fmt.Errorf("%w: truncated AES block", ErrRead)
			}
			if err := r.stripPadding(); err != nil {
				return err
			}
			r.done = true
			break
		}
		if err != nil {
			return err
		}
	}
	return nil
}

func (r *aesDecryptReader) stripPadding() error {
	if len(r.buf) == 0 {
		return nil
	}
	padLen := int(r.buf[len(r.buf)-1])
	if padLen == 0 || padLen > aes.BlockSize || padLen > len(r.buf) {
		return fmt.Errorf("%w: invalid PKCS#7 padding", ErrRead)
	}
	var bad byte
	for _, b := range r.buf[len(r.buf)-padLen:] {
		bad |= b ^ byte(padLen)
	}
	if bad != 0 {
		return fmt.Errorf("%w: invalid PKCS#7 padding", ErrRead)
	}
	r.buf = r.buf[:len(r.buf)-padLen]
	return nil
}

type aesEncryptWriter struct {
	dst           io.Writer
	cbc           cipher.BlockMode
	pending       [aes.BlockSize]byte
	pendingLen    int
	plaintextSize uint64
}

func newAESEncryptWriter(dst io.Writer, key, iv []byte) (*aesEncryptWriter, error) {
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	return &aesEncryptWriter{
		dst: dst,
		cbc: cipher.NewCBCEncrypter(block, iv),
	}, nil
}

func (w *aesEncryptWriter) Write(p []byte) (int, error) {
	w.plaintextSize += uint64(len(p))
	origLen := len(p)

	if w.pendingLen > 0 {
		take := min(aes.BlockSize-w.pendingLen, len(p))
		copy(w.pending[w.pendingLen:], p[:take])
		w.pendingLen += take
		p = p[take:]
		if w.pendingLen == aes.BlockSize {
			var enc [aes.BlockSize]byte
			w.cbc.CryptBlocks(enc[:], w.pending[:])
			if _, err := w.dst.Write(enc[:]); err != nil {
				return 0, err
			}
			w.pendingLen = 0
		}
	}

	full := len(p) - (len(p) % aes.BlockSize)
	if full > 0 {
		enc := make([]byte, full)
		w.cbc.CryptBlocks(enc, p[:full])
		if _, err := w.dst.Write(enc); err != nil {
			return 0, err
		}
		p = p[full:]
	}
	if len(p) > 0 {
		copy(w.pending[:], p)
		w.pendingLen = len(p)
	}
	return origLen, nil
}

func (w *aesEncryptWriter) Close() error {
	pad := byte(aes.BlockSize - w.pendingLen)
	for i := w.pendingLen; i < aes.BlockSize; i++ {
		w.pending[i] = pad
	}
	var enc [aes.BlockSize]byte
	w.cbc.CryptBlocks(enc[:], w.pending[:])
	_, err := w.dst.Write(enc[:])
	return err
}

func (w *aesEncryptWriter) PlaintextSize() uint64 { return w.plaintextSize }

// --- v3 Decrypt / Encrypt Readers & Writers ---

type secretstreamDecryptReader struct {
	src          io.Reader
	st           *secretstreamState
	remaining    uint64
	buf          []byte
	done         bool
	chunkScratch []byte
}

func newSecretstreamDecryptReader(src io.Reader, key, header []byte, plaintextSize uint64) (*secretstreamDecryptReader, error) {
	st, err := newSecretstreamPull(header, key)
	if err != nil {
		return nil, err
	}
	ctSize := CiphertextSize(plaintextSize, 3)
	return &secretstreamDecryptReader{
		src:          src,
		st:           st,
		remaining:    ctSize,
		chunkScratch: make([]byte, V3ChunkSize+V3ABytes),
	}, nil
}

func (r *secretstreamDecryptReader) Read(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	for len(r.buf) == 0 && !r.done {
		chunkMax := min(r.remaining, uint64(V3ChunkSize+V3ABytes))
		if chunkMax == 0 {
			return 0, fmt.Errorf("%w: missing final tag in secretstream", ErrRead)
		}
		n, err := io.ReadFull(r.src, r.chunkScratch[:chunkMax])
		if err != nil && err != io.ErrUnexpectedEOF {
			return 0, fmt.Errorf("%w: reading secretstream chunk: %w", ErrRead, err)
		}
		if uint64(n) < chunkMax {
			return 0, fmt.Errorf("%w: truncated secretstream chunk", ErrRead)
		}
		r.remaining -= uint64(n)
		pt, tag, err := r.st.pull(r.chunkScratch[:n], nil)
		if err != nil {
			return 0, fmt.Errorf("%w: %w", ErrRead, err)
		}
		if tag == tagFinal && r.remaining != 0 {
			return 0, fmt.Errorf("%w: unexpected final tag in secretstream", ErrRead)
		}
		if r.remaining == 0 && tag != tagFinal {
			return 0, fmt.Errorf("%w: missing final tag in secretstream", ErrRead)
		}
		r.buf = pt
		if tag == tagFinal {
			r.done = true
		}
	}
	n := copy(p, r.buf)
	r.buf = r.buf[n:]
	if len(r.buf) == 0 && r.done {
		return n, io.EOF
	}
	return n, nil
}

type secretstreamEncryptWriter struct {
	dst           io.Writer
	st            *secretstreamState
	buf           []byte
	out           []byte
	plaintextSize uint64
	closed        bool
}

func newSecretstreamEncryptWriter(dst io.Writer, key, header []byte) (*secretstreamEncryptWriter, error) {
	st, err := newSecretstreamPull(header, key)
	if err != nil {
		return nil, err
	}
	return &secretstreamEncryptWriter{
		dst: dst,
		st:  st,
	}, nil
}

func (w *secretstreamEncryptWriter) Write(p []byte) (int, error) {
	if w.closed {
		return 0, errors.New("securetar: write after close")
	}
	w.plaintextSize += uint64(len(p))
	w.buf = append(w.buf, p...)
	// Match Python: only flush full chunks when buffer strictly exceeds V3ChunkSize,
	// preserving any final <=1 MiB tail for Close with tagFinal.
	for len(w.buf) > V3ChunkSize {
		ct, err := w.st.pushInto(w.out, w.buf[:V3ChunkSize], nil, tagMessage)
		if err != nil {
			return 0, err
		}
		w.out = ct
		if _, err := w.dst.Write(ct); err != nil {
			return 0, err
		}
		n := copy(w.buf, w.buf[V3ChunkSize:])
		w.buf = w.buf[:n]
	}
	return len(p), nil
}

func (w *secretstreamEncryptWriter) Close() error {
	if w.closed {
		return nil
	}
	w.closed = true
	ct, err := w.st.pushInto(w.out, w.buf, nil, tagFinal)
	w.buf = nil
	w.out = nil
	if err != nil {
		return err
	}
	_, err = w.dst.Write(ct)
	return err
}

func (w *secretstreamEncryptWriter) PlaintextSize() uint64 { return w.plaintextSize }

// --- Libsodium crypto_secretstream_xchacha20poly1305 implementation ---

type secretstreamState struct {
	k     [32]byte
	nonce [12]byte // 4-byte LE counter + 8-byte inonce
}

func newSecretstreamPull(header, key []byte) (*secretstreamState, error) {
	if len(header) != V3HeaderSize {
		return nil, fmt.Errorf("invalid secretstream header length %d", len(header))
	}
	if len(key) != V3KeySize {
		return nil, fmt.Errorf("invalid secretstream key length %d", len(key))
	}
	subkey, err := chacha20.HChaCha20(key, header[:16])
	if err != nil {
		return nil, err
	}
	st := &secretstreamState{}
	copy(st.k[:], subkey)
	binary.LittleEndian.PutUint32(st.nonce[:4], 1)
	copy(st.nonce[4:], header[16:24])
	return st, nil
}

func newSecretstreamPush(key []byte) (header [V3HeaderSize]byte, st *secretstreamState, err error) {
	if _, err = rand.Read(header[:]); err != nil {
		return header, nil, err
	}
	st, err = newSecretstreamPull(header[:], key)
	return header, st, err
}

func (st *secretstreamState) push(m, ad []byte, tag byte) ([]byte, error) {
	return st.pushInto(nil, m, ad, tag)
}

func (st *secretstreamState) pushInto(dst, m, ad []byte, tag byte) ([]byte, error) {
	c, err := chacha20.NewUnauthenticatedCipher(st.k[:], st.nonce[:])
	if err != nil {
		return nil, err
	}

	var block [64]byte
	c.XORKeyStream(block[:], block[:]) // counter 0 -> Poly1305 one-time key in block[:32]
	macKey := block[:32]

	// libsodium sets the 64-byte tag block with tag in byte 0, and encrypts it with counter=1.
	var tagBlock [64]byte
	tagBlock[0] = tag
	c.XORKeyStream(tagBlock[:], tagBlock[:])
	encTag := tagBlock[0]

	need := len(m) + V3ABytes
	var out []byte
	if cap(dst) >= need {
		out = dst[:need]
	} else {
		out = make([]byte, need)
	}
	out[0] = encTag
	ciphertext := out[1 : 1+len(m)]
	c.XORKeyStream(ciphertext, m)

	var p poly1305State
	p.init(macKey)
	if len(ad) > 0 {
		p.update(ad)
		if rem := (-len(ad)) & 0x0f; rem != 0 {
			var zeros [16]byte
			p.update(zeros[:rem])
		}
	}
	p.update(tagBlock[:])
	p.update(ciphertext)
	totMsg := 64 + len(ciphertext)
	// Match libsodium's secretstream_xchacha20poly1305.c expression
	// `(0x10 - sizeof(block) + mlen) & 0xf` == `mlen & 0xf`.
	if rem := totMsg & 0x0f; rem != 0 {
		var zeros [16]byte
		p.update(zeros[:rem])
	}
	var lens [16]byte
	binary.LittleEndian.PutUint64(lens[:8], uint64(len(ad)))
	binary.LittleEndian.PutUint64(lens[8:], uint64(totMsg))
	p.update(lens[:])
	mac := p.finish()
	copy(out[1+len(m):], mac[:])

	// Advance counter / inonce XOR per libsodium secretstream_xchacha20poly1305.c.
	for i := range 8 {
		st.nonce[4+i] ^= mac[i]
	}
	st.incrementCounter(tag == tagRekey)
	return out, nil
}

func (st *secretstreamState) pull(in, ad []byte) ([]byte, byte, error) {
	if len(in) < V3ABytes {
		return nil, 0, errors.New("ciphertext shorter than secretstream overhead")
	}
	c, err := chacha20.NewUnauthenticatedCipher(st.k[:], st.nonce[:])
	if err != nil {
		return nil, 0, err
	}

	var block [64]byte
	c.XORKeyStream(block[:], block[:])
	macKey := block[:32]

	var encTagBlock [64]byte
	encTagBlock[0] = in[0]

	mlen := len(in) - V3ABytes
	ciphertext := in[1 : 1+mlen]
	receivedMAC := in[1+mlen:]

	// Verify MAC before decrypting.
	var p poly1305State
	p.init(macKey)
	if len(ad) > 0 {
		p.update(ad)
		if rem := (-len(ad)) & 0x0f; rem != 0 {
			var zeros [16]byte
			p.update(zeros[:rem])
		}
	}
	// libsodium builds tag stream on push, so encTagBlock[1..63] equals keystream[1..63], wait:
	// On push, tagBlock[1..63] was 0 XOR keystream = keystream! On pull we recover keystream!
	c.SetCounter(1)
	var keyStreamTag [64]byte
	c.XORKeyStream(keyStreamTag[:], keyStreamTag[:])
	tag := in[0] ^ keyStreamTag[0]

	var macTagBlock [64]byte
	macTagBlock[0] = in[0]
	copy(macTagBlock[1:], keyStreamTag[1:])

	p.update(macTagBlock[:])
	p.update(ciphertext)
	totMsg := 64 + len(ciphertext)
	// Match libsodium's secretstream_xchacha20poly1305.c expression
	// `(0x10 - sizeof(block) + mlen) & 0xf` == `mlen & 0xf`.
	if rem := totMsg & 0x0f; rem != 0 {
		var zeros [16]byte
		p.update(zeros[:rem])
	}
	var lens [16]byte
	binary.LittleEndian.PutUint64(lens[:8], uint64(len(ad)))
	binary.LittleEndian.PutUint64(lens[8:], uint64(totMsg))
	p.update(lens[:])
	expectedMAC := p.finish()

	if subtle.ConstantTimeCompare(expectedMAC[:], receivedMAC) != 1 {
		return nil, 0, errors.New("secretstream authentication failed")
	}

	plaintext := make([]byte, mlen)
	c.XORKeyStream(plaintext, ciphertext)

	for i := range 8 {
		st.nonce[4+i] ^= receivedMAC[i]
	}
	st.incrementCounter(tag == tagRekey)
	return plaintext, tag, nil
}

func (st *secretstreamState) incrementCounter(forceRekey bool) {
	ctr := binary.LittleEndian.Uint32(st.nonce[:4]) + 1
	binary.LittleEndian.PutUint32(st.nonce[:4], ctr)
	if ctr == 0 || forceRekey {
		st.rekey()
	}
}

func (st *secretstreamState) rekey() {
	var newKeyAndNonce [40]byte
	copy(newKeyAndNonce[:32], st.k[:])
	copy(newKeyAndNonce[32:], st.nonce[4:])
	c, _ := chacha20.NewUnauthenticatedCipher(st.k[:], st.nonce[:])
	c.XORKeyStream(newKeyAndNonce[:], newKeyAndNonce[:])
	copy(st.k[:], newKeyAndNonce[:32])
	copy(st.nonce[4:], newKeyAndNonce[32:])
	binary.LittleEndian.PutUint32(st.nonce[:4], 1)
}

// --- RFC 8439 Poly1305 (64-bit limbs, radix 2^44 / 2^44 / 2^42) ---

type poly1305State struct {
	r    [3]uint64
	h    [3]uint64
	pad  [2]uint64
	buf  [16]byte
	left int
}

func (p *poly1305State) init(key []byte) {
	t0 := binary.LittleEndian.Uint64(key[0:8])
	t1 := binary.LittleEndian.Uint64(key[8:16])

	// Clamp r: r &= 0x0ffffffc0ffffffc0ffffffc0fffffff
	t0 &= 0x0ffffffc0fffffff
	t1 &= 0x0ffffffc0ffffffc

	p.r[0] = t0 & 0xfffffffffff
	p.r[1] = ((t0 >> 44) | (t1 << 20)) & 0xfffffffffff
	p.r[2] = (t1 >> 24) & 0x3ffffffffff

	p.pad[0] = binary.LittleEndian.Uint64(key[16:24])
	p.pad[1] = binary.LittleEndian.Uint64(key[24:32])
}

func (p *poly1305State) update(m []byte) {
	if p.left > 0 {
		take := min(16-p.left, len(m))
		copy(p.buf[p.left:], m[:take])
		p.left += take
		m = m[take:]
		if p.left == 16 {
			p.blocks(p.buf[:], false)
			p.left = 0
		}
	}
	if len(m) >= 16 {
		n := len(m) &^ 15
		p.blocks(m[:n], false)
		m = m[n:]
	}
	if len(m) > 0 {
		copy(p.buf[:], m)
		p.left = len(m)
	}
}

func (p *poly1305State) blocks(m []byte, final bool) {
	const mask44 = (uint64(1) << 44) - 1
	const mask42 = (uint64(1) << 42) - 1
	var hibit uint64 = 1 << 40
	if final {
		hibit = 0
	}
	r0, r1, r2 := p.r[0], p.r[1], p.r[2]
	s1 := r1 * 20
	s2 := r2 * 20
	h0, h1, h2 := p.h[0], p.h[1], p.h[2]

	for len(m) >= 16 {
		t0 := binary.LittleEndian.Uint64(m[0:8])
		t1 := binary.LittleEndian.Uint64(m[8:16])
		h0 += t0 & mask44
		h1 += ((t0 >> 44) | (t1 << 20)) & mask44
		h2 += ((t1 >> 24) & mask42) | hibit

		// h *= r mod (2^130 - 5)
		d0h, d0l := bits.Mul64(h0, r0)
		d0bH, d0bL := bits.Mul64(h1, s2)
		d0cH, d0cL := bits.Mul64(h2, s1)

		var carry uint64
		d0l, carry = bits.Add64(d0l, d0bL, 0)
		d0h += d0bH + carry
		d0l, carry = bits.Add64(d0l, d0cL, 0)
		d0h += d0cH + carry

		d1h, d1l := bits.Mul64(h0, r1)
		d1bH, d1bL := bits.Mul64(h1, r0)
		d1cH, d1cL := bits.Mul64(h2, s2)
		d1l, carry = bits.Add64(d1l, d1bL, 0)
		d1h += d1bH + carry
		d1l, carry = bits.Add64(d1l, d1cL, 0)
		d1h += d1cH + carry

		d2h, d2l := bits.Mul64(h0, r2)
		d2bH, d2bL := bits.Mul64(h1, r1)
		d2cH, d2cL := bits.Mul64(h2, r0)
		d2l, carry = bits.Add64(d2l, d2bL, 0)
		d2h += d2bH + carry
		d2l, carry = bits.Add64(d2l, d2cL, 0)
		d2h += d2cH + carry

		c := (d0l >> 44) | (d0h << 20)
		h0 = d0l & mask44
		d1l, carry = bits.Add64(d1l, c, 0)
		d1h += carry
		c = (d1l >> 44) | (d1h << 20)
		h1 = d1l & mask44
		d2l, carry = bits.Add64(d2l, c, 0)
		d2h += carry
		c = (d2l >> 42) | (d2h << 22)
		h2 = d2l & mask42
		h0 += c * 5
		c = h0 >> 44
		h0 &= mask44
		h1 += c

		m = m[16:]
	}
	p.h[0], p.h[1], p.h[2] = h0, h1, h2
}

func (p *poly1305State) finish() [16]byte {
	const mask44 = (uint64(1) << 44) - 1
	const mask42 = (uint64(1) << 42) - 1
	if p.left > 0 {
		var tmp [16]byte
		copy(tmp[:], p.buf[:p.left])
		tmp[p.left] = 1
		p.blocks(tmp[:], true)
	}

	h0, h1, h2 := p.h[0], p.h[1], p.h[2]
	c := h1 >> 44
	h1 &= mask44
	h2 += c
	c = h2 >> 42
	h2 &= mask42
	h0 += c * 5
	c = h0 >> 44
	h0 &= mask44
	h1 += c
	c = h1 >> 44
	h1 &= mask44
	h2 += c
	c = h2 >> 42
	h2 &= mask42
	h0 += c * 5
	c = h0 >> 44
	h0 &= mask44
	h1 += c

	// Final compare against p = 2^130 - 5: g = h + 5; if g >= 2^130 take g - 2^130.
	g0 := h0 + 5
	c = g0 >> 44
	g0 &= mask44
	g1 := h1 + c
	c = g1 >> 44
	g1 &= mask44
	g2 := h2 + c - (1 << 42)

	mask := (g2 >> 63) - 1
	g0 &= mask
	g1 &= mask
	g2 &= mask
	mask = ^mask
	h0 = (h0 & mask) | g0
	h1 = (h1 & mask) | g1
	h2 = (h2 & mask) | g2

	f0 := h0 | (h1 << 44)
	f1 := (h1 >> 20) | (h2 << 24)

	var carry uint64
	f0, carry = bits.Add64(f0, p.pad[0], 0)
	f1, _ = bits.Add64(f1, p.pad[1], carry)

	var mac [16]byte
	binary.LittleEndian.PutUint64(mac[0:8], f0)
	binary.LittleEndian.PutUint64(mac[8:16], f1)
	return mac
}

// --- RFC 7693 BLAKE2b-256 keyed empty-message hash with salt & personalization ---

var blake2bIV = [8]uint64{
	0x6a09e667f3bcc908, 0xbb67ae8584caa73b, 0x3c6ef372fe94f82b, 0xa54ff53a5f1d36f1,
	0x510e527fade682d1, 0x9b05688c2b3e6c1f, 0x1f83d9abfb41bd6b, 0x5be0cd19137e2179,
}

var blake2bSigma = [12][16]uint8{
	{0, 1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15},
	{14, 10, 4, 8, 9, 15, 13, 6, 1, 12, 0, 2, 11, 7, 5, 3},
	{11, 8, 12, 0, 5, 2, 15, 13, 10, 14, 3, 6, 7, 1, 9, 4},
	{7, 9, 3, 1, 13, 12, 11, 14, 2, 6, 5, 10, 4, 0, 15, 8},
	{9, 0, 5, 7, 2, 4, 10, 15, 14, 1, 11, 12, 6, 8, 3, 13},
	{2, 12, 6, 10, 0, 11, 8, 3, 4, 13, 7, 5, 15, 14, 1, 9},
	{12, 5, 1, 15, 14, 13, 4, 10, 0, 7, 6, 3, 9, 2, 8, 11},
	{13, 11, 7, 14, 12, 1, 3, 9, 5, 0, 15, 4, 8, 6, 2, 10},
	{6, 15, 14, 9, 11, 3, 0, 8, 12, 2, 13, 7, 1, 4, 10, 5},
	{10, 2, 8, 4, 7, 6, 1, 5, 15, 11, 9, 14, 3, 12, 13, 0},
	{0, 1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15},
	{14, 10, 4, 8, 9, 15, 13, 6, 1, 12, 0, 2, 11, 7, 5, 3},
}

func blake2bSaltedEmpty(key, salt, person []byte) [32]byte {
	var param [64]byte
	param[0] = 32              // digest_length = 32
	param[1] = byte(len(key))  // key_length
	param[2] = 1               // fanout = 1
	param[3] = 1               // depth = 1
	copy(param[32:48], salt)   // zero-padded 16-byte salt
	copy(param[48:64], person) // zero-padded 16-byte personalization

	var h [8]uint64
	for i := range 8 {
		h[i] = blake2bIV[i] ^ binary.LittleEndian.Uint64(param[i*8:(i+1)*8])
	}

	// Empty message with non-empty key consists of a single padded key block (128 bytes).
	var block [128]byte
	copy(block[:], key)
	var m [16]uint64
	for i := range 16 {
		m[i] = binary.LittleEndian.Uint64(block[i*8 : (i+1)*8])
	}

	var v [16]uint64
	copy(v[:8], h[:])
	copy(v[8:], blake2bIV[:])
	v[12] ^= 128   // t0 = 128 bytes processed (padded key block)
	v[14] = ^v[14] // f0 = final block flag

	g := func(a, b, c, d int, x, y uint64) {
		v[a] = v[a] + v[b] + x
		v[d] = bits.RotateLeft64(v[d]^v[a], -32)
		v[c] = v[c] + v[d]
		v[b] = bits.RotateLeft64(v[b]^v[c], -24)
		v[a] = v[a] + v[b] + y
		v[d] = bits.RotateLeft64(v[d]^v[a], -16)
		v[c] = v[c] + v[d]
		v[b] = bits.RotateLeft64(v[b]^v[c], -63)
	}
	for r := range 12 {
		s := &blake2bSigma[r]
		g(0, 4, 8, 12, m[s[0]], m[s[1]])
		g(1, 5, 9, 13, m[s[2]], m[s[3]])
		g(2, 6, 10, 14, m[s[4]], m[s[5]])
		g(3, 7, 11, 15, m[s[6]], m[s[7]])
		g(0, 5, 10, 15, m[s[8]], m[s[9]])
		g(1, 6, 11, 12, m[s[10]], m[s[11]])
		g(2, 7, 8, 13, m[s[12]], m[s[13]])
		g(3, 4, 9, 14, m[s[14]], m[s[15]])
	}
	var out [32]byte
	for i := range 4 {
		val := h[i] ^ v[i] ^ v[i+8]
		binary.LittleEndian.PutUint64(out[i*8:(i+1)*8], val)
	}
	return out
}
