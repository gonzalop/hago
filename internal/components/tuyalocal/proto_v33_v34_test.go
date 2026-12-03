package tuyalocal

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/rand"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"io"
	"maps"
	"net"
	"sync"
	"testing"
	"time"
)

func mustDecodeHex(t *testing.T, s string) []byte {
	t.Helper()
	b, err := hex.DecodeString(s)
	if err != nil {
		t.Fatalf("hex decode: %v", err)
	}
	return b
}

// TestTinyTuyaWireVectors cross-checks our v3.3, v3.4, and UDP codecs
// byte-for-byte against frames produced by Python tinytuya==1.20.0.
func TestTinyTuyaWireVectors(t *testing.T) {
	key := []byte("0123456789abcdef")
	ln := mustDecodeHex(t, "00112233445566778899aabbccddeeff")
	rn := mustDecodeHex(t, "ffeeddccbbaa99887766554433221100")

	// v3.3 DP_QUERY (0x0a)
	wantV33Query := mustDecodeHex(t, "000055aa000000010000000a0000004859723f68a82a1f6ebc7f18f7904701a4702ef4757cd2e12719b709037f799b52e165b334a79bd2626fdbc88209ef0f9e6e595054990a5d2a0779fa43f44ecd472ee9bfa20000aa55")
	encQ33, err := aesECBEncrypt(key, []byte(`{"gwId":"dev33","devId":"dev33","uid":"dev33","t":"1700000000"}`))
	if err != nil {
		t.Fatalf("aesECBEncrypt v33 query: %v", err)
	}
	gotV33Query := encodeFrame55AA(nil, 1, cmdDPQuery, encQ33)
	if !bytes.Equal(gotV33Query, wantV33Query) {
		t.Fatalf("v3.3 query mismatch:\n got  %x\n want %x", gotV33Query, wantV33Query)
	}

	// v3.3 CONTROL (0x07) — "3.3" header outside ECB ciphertext
	wantV33Ctrl := mustDecodeHex(t, "000055aa000000020000000700000067332e330000000000000000000000003db201ce1d8acb3f95b616497441babf5999b838757ca1e9198152e112affee677a161492d5232dcc0b97c0f2e2ad0e841fb8ef70a70a27b93a7e74ffe75426303000aeb4ff51d29188f82e4a162a1f66a6523d80000aa55")
	encC33, err := aesECBEncrypt(key, []byte(`{"devId":"dev33","uid":"dev33","t":"1700000000","dps":{"1":true}}`))
	if err != nil {
		t.Fatalf("aesECBEncrypt v33 ctrl: %v", err)
	}
	gotV33Ctrl := encodeFrame55AA(nil, 2, cmdControl, append(bytes.Clone(v33ProtocolHeader), encC33...))
	if !bytes.Equal(gotV33Ctrl, wantV33Ctrl) {
		t.Fatalf("v3.3 control mismatch:\n got  %x\n want %x", gotV33Ctrl, wantV33Ctrl)
	}

	// v3.3 STATUS (0x08) decode
	v33Status := mustDecodeHex(t, "000055aa00000005000000080000003b00000000332e33000000000000000000000000c27ee03f8be481e63320de7dc6eb429697843c5451d2d592498b26d4a57efe160f29d6460000aa55")
	rf33, err := readFrame55AA(bytes.NewReader(v33Status), nil, true)
	if err != nil {
		t.Fatalf("readFrame55AA v33 status: %v", err)
	}
	if rf33.seqno != 5 || rf33.cmd != cmdStatus || rf33.retcode != 0 {
		t.Fatalf("unexpected v33 header: %+v", rf33)
	}
	plain33, err := aesECBDecrypt(key, rf33.payload[15:])
	if err != nil {
		t.Fatalf("decrypt v33 status: %v", err)
	}
	dps33, ok := parseDPsPayload(plain33)
	if !ok || dps33["1"] != true || dps33["2"] != int64(1500) {
		t.Fatalf("unexpected v33 dps: %v (ok=%v)", dps33, ok)
	}

	// v3.4 session key derivation
	wantSKey34 := mustDecodeHex(t, "31e27f7c3b91dc3173ef57bf4f693ceb")
	skey34, err := deriveSessionKeyV34(key, ln, rn)
	if err != nil {
		t.Fatalf("deriveSessionKeyV34: %v", err)
	}
	if !bytes.Equal(skey34, wantSKey34) {
		t.Fatalf("v3.4 session key mismatch: got %x, want %x", skey34, wantSKey34)
	}

	// v3.4 DP_QUERY_NEW (0x10)
	wantV34Query := mustDecodeHex(t, "000055aa000000010000001000000034c9cb2f6643ecb4a2d5cc488fbccb4433075c0031de9dd61ae2aaf223eb295d599ffeaf961206181dba0ee0d13f98808e0000aa55")
	encQ34, err := aesECBEncrypt(skey34, []byte(`{}`))
	if err != nil {
		t.Fatalf("aesECBEncrypt v34 query: %v", err)
	}
	gotV34Query := encodeFrame55AA(skey34, 1, cmdDPQueryNew, encQ34)
	if !bytes.Equal(gotV34Query, wantV34Query) {
		t.Fatalf("v3.4 query mismatch:\n got  %x\n want %x", gotV34Query, wantV34Query)
	}

	// v3.4 CONTROL_NEW (0x0d) — "3.4" header inside ECB ciphertext
	wantV34Ctrl := mustDecodeHex(t, "000055aa000000020000000d000000745bb649817215f6bc8c0f22c98d2484743998b27653b6ba430845a11375c132cc101b4496758cfd4336facc395758c2c83374ffd25586f710eb379e02646ba650fc35961d4506dcedad88d997e00e00db2403f7633fa01732d7d987032d7b612b9fd3be7e652a2f3ee7ff35e25045fe9c0000aa55")
	encC34, err := aesECBEncrypt(skey34, append(bytes.Clone(v34ProtocolHeader), []byte(`{"protocol":5,"t":1700000000,"data":{"dps":{"1":false}}}`)...))
	if err != nil {
		t.Fatalf("aesECBEncrypt v34 ctrl: %v", err)
	}
	gotV34Ctrl := encodeFrame55AA(skey34, 2, cmdControlNew, encC34)
	if !bytes.Equal(gotV34Ctrl, wantV34Ctrl) {
		t.Fatalf("v3.4 control mismatch:\n got  %x\n want %x", gotV34Ctrl, wantV34Ctrl)
	}

	// v3.4 STATUS (0x08) decode
	v34Status := mustDecodeHex(t, "000055aa000000070000000800000068000000005bb649817215f6bc8c0f22c98d24847450ad10c979528a5144c92d677f3a16828165f6d0eb1147bedf465cf3f25f4214ea3405fe11eaa1bc6f83ca2a8b128581e603265a4b96045a316e0af5aa18e80757f10e09b103b681eb80a3cdfed90c8a0000aa55")
	rf34, err := readFrame55AA(bytes.NewReader(v34Status), skey34, true)
	if err != nil {
		t.Fatalf("readFrame55AA v34 status: %v", err)
	}
	if rf34.seqno != 7 || rf34.cmd != cmdStatus || rf34.retcode != 0 {
		t.Fatalf("unexpected v34 header: %+v", rf34)
	}
	plain34, err := aesECBDecrypt(skey34, rf34.payload)
	if err != nil {
		t.Fatalf("decrypt v34 status: %v", err)
	}
	dps34, ok := parseDPsPayload(plain34)
	if !ok || dps34["1"] != false || dps34["2"] != int64(2400) {
		t.Fatalf("unexpected v34 dps: %v (ok=%v)", dps34, ok)
	}
}

// startFakeTuya55AA launches a loopback mock Tuya v3.3 or v3.4 TCP device.
func startFakeTuya55AA(t *testing.T, version string, localKey string, initialDPs map[string]any) (string, func()) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}

	var (
		mu   sync.Mutex
		dps  = map[string]any{}
		done = make(chan struct{})
	)
	maps.Copy(dps, initialDPs)

	encodeDevResp := func(key []byte, hmacKey []byte, seqno, cmd uint32, plain []byte) []byte {
		var body []byte
		if len(plain) > 0 {
			enc, err := aesECBEncrypt(key, plain)
			if err != nil {
				return nil
			}
			body = enc
		}
		withRet := make([]byte, 4+len(body))
		binary.BigEndian.PutUint32(withRet[:4], 0)
		copy(withRet[4:], body)
		return encodeFrame55AA(hmacKey, seqno, cmd, withRet)
	}

	go func() {
		defer close(done)
		key := []byte(localKey)
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go func(c net.Conn) {
				defer func() { _ = c.Close() }()
				sessKey := key
				var hmacKey []byte

				if version == ProtocolVersion34 {
					// Step 1: SESS_KEY_NEG_START (0x03)
					f1, err := readFrame55AA(c, key, false)
					if err != nil || f1.cmd != cmdSessKeyNegStart {
						return
					}
					localNonce, err := aesECBDecrypt(key, f1.payload)
					if err != nil || len(localNonce) != 16 {
						return
					}
					remoteNonce := make([]byte, 16)
					_, _ = io.ReadFull(rand.Reader, remoteNonce)
					respPlain := append(bytes.Clone(remoteNonce), hmacSHA256(key, localNonce)...)
					if _, err := c.Write(encodeDevResp(key, key, f1.seqno, cmdSessKeyNegResp, respPlain)); err != nil {
						return
					}
					// Step 3: SESS_KEY_NEG_FINISH (0x05)
					f3, err := readFrame55AA(c, key, false)
					if err != nil || f3.cmd != cmdSessKeyNegFinish {
						return
					}
					clientHMAC, err := aesECBDecrypt(key, f3.payload)
					if err != nil || !hmac.Equal(clientHMAC, hmacSHA256(key, remoteNonce)) {
						return
					}
					sessKey, err = deriveSessionKeyV34(key, localNonce, remoteNonce)
					if err != nil {
						return
					}
					hmacKey = sessKey
				}

				for {
					f, err := readFrame55AA(c, hmacKey, false)
					if err != nil {
						return
					}
					p := f.payload
					if version == ProtocolVersion33 && bytes.HasPrefix(p, []byte("3.3")) && len(p) >= 15 {
						p = p[15:]
					}
					var plain []byte
					if len(p) > 0 {
						plain, err = aesECBDecrypt(sessKey, p)
						if err != nil {
							return
						}
					}
					switch f.cmd {
					case cmdDPQuery, cmdDPQueryNew:
						mu.Lock()
						b, _ := json.Marshal(map[string]any{"dps": dps})
						mu.Unlock()
						_, _ = c.Write(encodeDevResp(sessKey, hmacKey, f.seqno, f.cmd, b))
					case cmdControl, cmdControlNew:
						if parsed, ok := parseDPsPayload(plain); ok {
							mu.Lock()
							maps.Copy(dps, parsed)
							b, _ := json.Marshal(map[string]any{"dps": dps})
							mu.Unlock()
							// Send ack + STATUS push
							_, _ = c.Write(encodeDevResp(sessKey, hmacKey, f.seqno, f.cmd, nil))
							if version == ProtocolVersion33 {
								enc, _ := aesECBEncrypt(sessKey, b)
								withHdr := append(bytes.Clone(v33ProtocolHeader), enc...)
								withRet := make([]byte, 4+len(withHdr))
								copy(withRet[4:], withHdr)
								_, _ = c.Write(encodeFrame55AA(nil, 99, cmdStatus, withRet))
							} else {
								_, _ = c.Write(encodeDevResp(sessKey, hmacKey, 99, cmdStatus, append(bytes.Clone(v34ProtocolHeader), b...)))
							}
						}
					case cmdHeartBeat:
						_, _ = c.Write(encodeDevResp(sessKey, hmacKey, f.seqno, cmdHeartBeat, nil))
					}
				}
			}(conn)
		}
	}()

	return ln.Addr().String(), func() {
		_ = ln.Close()
		<-done
	}
}

func TestFakeTuyaV33AndV34EndToEnd(t *testing.T) {
	for _, tc := range []struct {
		name        string
		serverVer   string
		dialVer     string
		wantClientV string
	}{
		{name: "v3.3_explicit", serverVer: ProtocolVersion33, dialVer: ProtocolVersion33, wantClientV: ProtocolVersion33},
		{name: "v3.4_explicit", serverVer: ProtocolVersion34, dialVer: ProtocolVersion34, wantClientV: ProtocolVersion34},
		{name: "v3.3_auto", serverVer: ProtocolVersion33, dialVer: ProtocolVersionAuto, wantClientV: ProtocolVersion33},
		{name: "v3.4_auto", serverVer: ProtocolVersion34, dialVer: ProtocolVersionAuto, wantClientV: ProtocolVersion34},
	} {
		t.Run(tc.name, func(t *testing.T) {
			addr, stop := startFakeTuya55AA(t, tc.serverVer, testLocalKey, map[string]any{"1": true, "2": 1800})
			defer stop()

			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()

			cl, err := dial(ctx, addr, testDeviceID, testLocalKey, tc.dialVer)
			if err != nil {
				t.Fatalf("dial(%s): %v", tc.dialVer, err)
			}
			defer func() { _ = cl.Close() }()

			if cl.version != tc.wantClientV {
				t.Fatalf("client version = %q, want %q", cl.version, tc.wantClientV)
			}

			if err := cl.QueryDPs(); err != nil {
				t.Fatalf("QueryDPs: %v", err)
			}
			rf, err := cl.ReadFrame(2 * time.Second)
			if err != nil {
				t.Fatalf("ReadFrame(query): %v", err)
			}
			dps, ok := parseDPsPayload(rf.payload)
			if !ok || dps["1"] != true || dps["2"] != int64(1800) {
				t.Fatalf("initial dps = %v (ok=%v)", dps, ok)
			}

			if err := cl.SetDPs(map[string]any{"1": false, "2": 2200}); err != nil {
				t.Fatalf("SetDPs: %v", err)
			}
			// Read ack + STATUS push.
			var gotStatus map[string]any
			for range 2 {
				rf, err := cl.ReadFrame(2 * time.Second)
				if err != nil {
					t.Fatalf("ReadFrame(set): %v", err)
				}
				if rf.cmd == cmdStatus {
					gotStatus, _ = parseDPsPayload(rf.payload)
				}
			}
			if gotStatus == nil || gotStatus["1"] != false || gotStatus["2"] != int64(2200) {
				t.Fatalf("status push dps = %v", gotStatus)
			}

			if err := cl.Heartbeat(); err != nil {
				t.Fatalf("Heartbeat: %v", err)
			}
			hb, err := cl.ReadFrame(2 * time.Second)
			if err != nil || hb.cmd != cmdHeartBeat {
				t.Fatalf("heartbeat resp = (%+v, %v)", hb, err)
			}
		})
	}
}

func TestFrame55AAValidationAndNormalize(t *testing.T) {
	key := []byte(testLocalKey)
	validCRC := encodeFrame55AA(nil, 1, cmdDPQuery, []byte("hello"))
	validHMAC := encodeFrame55AA(key, 1, cmdDPQueryNew, []byte("hello"))

	// Corrupt CRC.
	badCRC := bytes.Clone(validCRC)
	badCRC[len(badCRC)-5] ^= 0x01
	if _, err := readFrame55AA(bytes.NewReader(badCRC), nil, false); err == nil {
		t.Fatal("expected CRC mismatch error")
	}

	// Corrupt HMAC.
	badHMAC := bytes.Clone(validHMAC)
	badHMAC[len(badHMAC)-5] ^= 0x01
	if _, err := readFrame55AA(bytes.NewReader(badHMAC), key, false); err == nil {
		t.Fatal("expected HMAC mismatch error")
	}

	// Corrupt suffix.
	badSuffix := bytes.Clone(validCRC)
	badSuffix[len(badSuffix)-1] ^= 0xff
	if _, err := readFrame55AA(bytes.NewReader(badSuffix), nil, false); err == nil {
		t.Fatal("expected suffix error")
	}

	// Bad PKCS7 padding.
	if _, err := pkcs7Unpad([]byte("123456789012345\x00"), 16); err == nil {
		t.Fatal("expected PKCS7 zero-pad error")
	}
	if _, err := pkcs7Unpad([]byte("12345678901234\x01\x02"), 16); err == nil {
		t.Fatal("expected PKCS7 corrupt-pad error")
	}

	// normalizeProtocolVersion cases.
	for in, want := range map[string]string{
		"":     ProtocolVersion35,
		"3.5":  ProtocolVersion35,
		"3.4":  ProtocolVersion34,
		"3.3":  ProtocolVersion33,
		"AUTO": ProtocolVersionAuto,
	} {
		got, err := normalizeProtocolVersion(in)
		if err != nil || got != want {
			t.Fatalf("normalizeProtocolVersion(%q) = (%q, %v), want (%q, nil)", in, got, err, want)
		}
	}
	if _, err := normalizeProtocolVersion("3.1"); err == nil {
		t.Fatal("expected error for unsupported version 3.1")
	}
}

func TestHandshakeV34AndAutoWrongKey(t *testing.T) {
	// v3.4 wrong key must fail handshake.
	addr34, stop34 := startFakeTuya55AA(t, ProtocolVersion34, testLocalKey, map[string]any{"1": true})
	defer stop34()

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if _, err := dialV34(ctx, addr34, testDeviceID, "wrongkey12345678"); err == nil {
		t.Fatal("expected dialV34 error with wrong local_key")
	}

	// v3.4 tampered remote HMAC must fail handshakeV34.
	c1, c2 := net.Pipe()
	defer func() { _ = c1.Close(); _ = c2.Close() }()
	key := []byte(testLocalKey)
	go func() {
		f, err := readFrame55AA(c2, key, false)
		if err != nil {
			return
		}
		localNonce, err := aesECBDecrypt(key, f.payload)
		if err != nil {
			return
		}
		badMac := hmacSHA256(key, localNonce)
		badMac[0] ^= 0xff
		enc, _ := aesECBEncrypt(key, append(make([]byte, 16), badMac...))
		withRet := make([]byte, 4+len(enc))
		copy(withRet[4:], enc)
		_, _ = c2.Write(encodeFrame55AA(key, f.seqno, cmdSessKeyNegResp, withRet))
	}()
	cl := &client{conn: c1, version: ProtocolVersion34}
	if err := cl.handshakeV34(key); err == nil {
		t.Fatal("expected handshakeV34 error on HMAC mismatch")
	}

	// v3.3 wrong key in auto mode must fail (proves QueryDPs probe checks key).
	addr33, stop33 := startFakeTuya55AA(t, ProtocolVersion33, testLocalKey, map[string]any{"1": true})
	defer stop33()
	if _, err := dial(ctx, addr33, testDeviceID, "wrongkey12345678", ProtocolVersionAuto); err == nil {
		t.Fatal("expected dial(auto) error against v3.3 device with wrong local_key")
	}
}
