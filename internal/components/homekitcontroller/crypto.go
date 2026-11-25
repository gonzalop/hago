package homekitcontroller

import (
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha512"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net"
	"sync"

	"golang.org/x/crypto/chacha20poly1305"
	"golang.org/x/crypto/curve25519"
	"golang.org/x/crypto/hkdf"
)

// RFC 5054 3072-bit SRP-6a prime N (used by HAP Pair-Setup).
const srp3072NHex = "" +
	"FFFFFFFFFFFFFFFFC90FDAA22168C234C4C6628B80DC1CD129024E08" +
	"8A67CC74020BBEA63B139B22514A08798E3404DDEF9519B3CD3A431B" +
	"302B0A6DF25F14374FE1356D6D51C245E485B576625E7EC6F44C42E9" +
	"A637ED6B0BFF5CB6F406B7EDEE386BFB5A899FA5AE9F24117C4B1FE6" +
	"49286651ECE45B3DC2007CB8A163BF0598DA48361C55D39A69163FA8" +
	"FD24CF5F83655D23DCA3AD961C62F356208552BB9ED529077096966D" +
	"670C354E4ABC9804F1746C08CA18217C32905E462E36CE3BE39E772C" +
	"180E86039B2783A2EC07A28FB5C55DF06F4C52C9DE2BCBF695581718" +
	"3995497CEA956AE515D2261898FA051015728E5A8AAAC42DAD33170D" +
	"04507A33A85521ABDF1CBA64ECFB850458DBEF0A8AEA71575D060C7D" +
	"B3970F85A6E1E4C7ABF5AE8CDB0933D71E8C94E04A25619DCEE3D226" +
	"1AD2EE6BF12FFA06D98A0864D87602733EC86A64521F2B18177B200C" +
	"BBE117577A615D6C770988C0BAD946E208E24FA074E5AB3143DB5BFC" +
	"E0FD108E4B82D120A93AD2CAFFFFFFFFFFFFFFFF"

var (
	srpN = func() *big.Int {
		n, ok := new(big.Int).SetString(srp3072NHex, 16)
		if !ok {
			panic("invalid SRP 3072-bit prime")
		}
		return n
	}()
	srpG    = big.NewInt(5)
	srpNLen = (srpN.BitLen() + 7) / 8 // 384 bytes
)

func padBig(n *big.Int, size int) []byte {
	b := n.Bytes()
	if len(b) >= size {
		return b[len(b)-size:]
	}
	out := make([]byte, size)
	copy(out[size-len(b):], b)
	return out
}

func sha512Sum(parts ...[]byte) []byte {
	h := sha512.New()
	for _, p := range parts {
		h.Write(p)
	}
	return h.Sum(nil)
}

func hkdfSHA512(secret, salt, info []byte) ([]byte, error) {
	r := hkdf.New(sha512.New, secret, salt, info)
	key := make([]byte, 32)
	if _, err := io.ReadFull(r, key); err != nil {
		return nil, err
	}
	return key, nil
}

func hapNonceString(s string) []byte {
	// HAP uses 12-byte ChaCha20-Poly1305 nonces: 4 zero bytes + 8-byte ASCII label.
	nonce := make([]byte, 12)
	copy(nonce[4:], []byte(s))
	return nonce
}

func hapNonceCounter(n uint64) []byte {
	nonce := make([]byte, 12)
	binary.LittleEndian.PutUint64(nonce[4:], n)
	return nonce
}

func hapSeal(key, nonce, plaintext, aad []byte) ([]byte, error) {
	aead, err := chacha20poly1305.New(key)
	if err != nil {
		return nil, err
	}
	return aead.Seal(nil, nonce, plaintext, aad), nil
}

func hapOpen(key, nonce, ciphertext, aad []byte) ([]byte, error) {
	aead, err := chacha20poly1305.New(key)
	if err != nil {
		return nil, err
	}
	return aead.Open(nil, nonce, ciphertext, aad)
}

// srpClient implements RFC 5054 / HAP Pair-Setup SRP-6a (3072-bit, SHA-512).
type srpClient struct {
	username string
	password string
	a        *big.Int
	A        *big.Int
	S        []byte
	K        []byte
	M1       []byte
	M2       []byte
}

func newSRPClient(username, password string) (*srpClient, error) {
	privBytes := make([]byte, 32)
	if _, err := io.ReadFull(rand.Reader, privBytes); err != nil {
		return nil, err
	}
	a := new(big.Int).SetBytes(privBytes)
	A := new(big.Int).Exp(srpG, a, srpN)
	return &srpClient{
		username: username,
		password: password,
		a:        a,
		A:        A,
	}, nil
}

// compute processes the server's salt and public key B, computing session key K
// and proofs M1 (client) and M2 (expected server).
func (c *srpClient) compute(salt, pubB []byte) error {
	B := new(big.Int).SetBytes(pubB)
	if new(big.Int).Mod(B, srpN).Sign() == 0 {
		return errors.New("srp: invalid server public key B (B mod N == 0)")
	}

	// k = H(N || PAD(g))
	kBytes := sha512Sum(padBig(srpN, srpNLen), padBig(srpG, srpNLen))
	k := new(big.Int).SetBytes(kBytes)

	// u = H(PAD(A) || PAD(B))
	padA := padBig(c.A, srpNLen)
	padB := padBig(B, srpNLen)
	u := new(big.Int).SetBytes(sha512Sum(padA, padB))
	if u.Sign() == 0 {
		return errors.New("srp: invalid scrambling parameter u == 0")
	}

	// x = H(salt || H(username || ":" || password))
	inner := sha512Sum([]byte(c.username + ":" + c.password))
	x := new(big.Int).SetBytes(sha512Sum(salt, inner))

	// S = (B - k * g^x)^(a + u*x) mod N
	gx := new(big.Int).Exp(srpG, x, srpN)
	kgx := new(big.Int).Mul(k, gx)
	kgx.Mod(kgx, srpN)
	base := new(big.Int).Sub(B, kgx)
	base.Mod(base, srpN)
	if base.Sign() < 0 {
		base.Add(base, srpN)
	}
	exp := new(big.Int).Add(c.a, new(big.Int).Mul(u, x))
	S := new(big.Int).Exp(base, exp, srpN)

	c.S = padBig(S, srpNLen)
	c.K = sha512Sum(c.S)

	// M1 = H(H(N) XOR H(g) || H(username) || salt || A || B || K)
	hN := sha512Sum(padBig(srpN, srpNLen))
	hG := sha512Sum(srpG.Bytes())
	hNXorG := make([]byte, len(hN))
	for i := range hN {
		hNXorG[i] = hN[i] ^ hG[i]
	}
	hI := sha512Sum([]byte(c.username))
	c.M1 = sha512Sum(hNXorG, hI, salt, c.A.Bytes(), B.Bytes(), c.K)
	c.M2 = sha512Sum(c.A.Bytes(), c.M1, c.K)
	return nil
}

// PairingData holds the persistent HAP IP pairing credentials matching HA's
// config entry data schema.
type PairingData struct {
	AccessoryPairingID string
	AccessoryIP        string
	AccessoryIPs       []string
	AccessoryPort      int
	AccessoryLTPK      string // hex-encoded 32-byte Ed25519 public key
	IOSPairingID       string // UUID string
	IOSDeviceLTSK      string // hex-encoded 32-byte Ed25519 seed (or 64-byte privkey)
	IOSDeviceLTPK      string // hex-encoded 32-byte Ed25519 public key
}

func (p PairingData) ed25519PrivateKey() (ed25519.PrivateKey, error) {
	raw, err := hex.DecodeString(p.IOSDeviceLTSK)
	if err != nil {
		return nil, fmt.Errorf("invalid iOSDeviceLTSK hex: %w", err)
	}
	switch len(raw) {
	case ed25519.SeedSize:
		return ed25519.NewKeyFromSeed(raw), nil
	case ed25519.PrivateKeySize:
		return ed25519.PrivateKey(raw), nil
	default:
		return nil, fmt.Errorf("unexpected iOSDeviceLTSK length %d", len(raw))
	}
}

func (p PairingData) accessoryPublicKey() (ed25519.PublicKey, error) {
	raw, err := hex.DecodeString(p.AccessoryLTPK)
	if err != nil {
		return nil, fmt.Errorf("invalid AccessoryLTPK hex: %w", err)
	}
	if len(raw) != ed25519.PublicKeySize {
		return nil, fmt.Errorf("unexpected AccessoryLTPK length %d", len(raw))
	}
	return ed25519.PublicKey(raw), nil
}

// x25519Keypair generates an ephemeral Curve25519 key pair.
func x25519Keypair() (priv, pub []byte, err error) {
	priv = make([]byte, 32)
	if _, err = io.ReadFull(rand.Reader, priv); err != nil {
		return nil, nil, err
	}
	pub, err = curve25519.X25519(priv, curve25519.Basepoint)
	if err != nil {
		return nil, nil, err
	}
	return priv, pub, nil
}

// hapSessionConn wraps a net.Conn with HAP IP AEAD framing (HAP §6.5.2):
// each frame is [2-byte LE plaintext len (AAD)][ciphertext][16-byte tag],
// with plaintext blocks of at most 1024 bytes and separate read/write nonces.
type hapSessionConn struct {
	raw net.Conn

	writeMu    sync.Mutex
	writeKey   []byte
	writeCount uint64

	readMu    sync.Mutex
	readKey   []byte
	readCount uint64
	readBuf   []byte
}

func newHAPSessionConn(raw net.Conn, writeKey, readKey []byte) *hapSessionConn {
	return &hapSessionConn{
		raw:      raw,
		writeKey: writeKey,
		readKey:  readKey,
	}
}

const maxHAPBlockSize = 1024

func (c *hapSessionConn) Write(p []byte) (int, error) {
	c.writeMu.Lock()
	defer c.writeMu.Unlock()

	total := 0
	for len(p) > 0 {
		n := min(len(p), maxHAPBlockSize)
		chunk := p[:n]
		var aad [2]byte
		binary.LittleEndian.PutUint16(aad[:], uint16(n))

		sealed, err := hapSeal(c.writeKey, hapNonceCounter(c.writeCount), chunk, aad[:])
		if err != nil {
			return total, err
		}
		c.writeCount++

		frame := make([]byte, 2+len(sealed))
		copy(frame[:2], aad[:])
		copy(frame[2:], sealed)
		if _, err := c.raw.Write(frame); err != nil {
			return total, err
		}
		total += n
		p = p[n:]
	}
	return total, nil
}

func (c *hapSessionConn) Read(p []byte) (int, error) {
	c.readMu.Lock()
	defer c.readMu.Unlock()

	if len(c.readBuf) > 0 {
		n := copy(p, c.readBuf)
		c.readBuf = c.readBuf[n:]
		return n, nil
	}

	var aad [2]byte
	if _, err := io.ReadFull(c.raw, aad[:]); err != nil {
		return 0, err
	}
	plainLen := int(binary.LittleEndian.Uint16(aad[:]))
	if plainLen > maxHAPBlockSize {
		return 0, fmt.Errorf("hap: invalid encrypted block length %d", plainLen)
	}
	cipherFrame := make([]byte, plainLen+chacha20poly1305.Overhead)
	if _, err := io.ReadFull(c.raw, cipherFrame); err != nil {
		return 0, err
	}
	plain, err := hapOpen(c.readKey, hapNonceCounter(c.readCount), cipherFrame, aad[:])
	if err != nil {
		return 0, fmt.Errorf("hap: decrypt block %d: %w", c.readCount, err)
	}
	c.readCount++

	n := copy(p, plain)
	if n < len(plain) {
		c.readBuf = append(c.readBuf[:0], plain[n:]...)
	}
	return n, nil
}

func (c *hapSessionConn) Close() error {
	return c.raw.Close()
}
