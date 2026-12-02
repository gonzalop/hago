package securetar

import (
	"archive/tar"
	"bytes"
	"crypto/rand"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"testing"
	"time"
)

func TestLibsodiumVectors(t *testing.T) {
	rk, vk := deriveV3RootAndValidation("testpass", []byte("0123456789abcdef"), []byte("fedcba9876543210"))
	if got, want := hex.EncodeToString(rk[:]), "6c5dc52351b01dd369ad93c815ae7e4332f044f3d3adb7c28991dd3eb5c8211d"; got != want {
		t.Fatalf("root key:\n got %s\nwant %s", got, want)
	}
	if got, want := hex.EncodeToString(vk[:]), "7fcdf96b2f331212e251bd76a58e329bb75342df4802277316a945ae8610b60d"; got != want {
		t.Fatalf("validation key:\n got %s\nwant %s", got, want)
	}

	var fixedHdr [24]byte
	for i := range fixedHdr {
		fixedHdr[i] = byte(i)
	}
	pushSt, err := newSecretstreamPull(fixedHdr[:], rk[:])
	if err != nil {
		t.Fatal(err)
	}
	ct1, err := pushSt.push([]byte("hello"), nil, tagMessage)
	if err != nil {
		t.Fatal(err)
	}
	if got, want := hex.EncodeToString(ct1), "c89995ba1345568987d7cb8847f7a3aa7d96e436b301"; got != want {
		t.Fatalf("ct1:\n got %s\nwant %s", got, want)
	}
	ct2, err := pushSt.push([]byte("world"), []byte("ad"), tagFinal)
	if err != nil {
		t.Fatal(err)
	}
	if got, want := hex.EncodeToString(ct2), "83373bc5365812a20847c0406fc9fbcdaf0bf34e04f5"; got != want {
		t.Fatalf("ct2:\n got %s\nwant %s", got, want)
	}

	pullSt, err := newSecretstreamPull(fixedHdr[:], rk[:])
	if err != nil {
		t.Fatal(err)
	}
	pt1, tag1, err := pullSt.pull(ct1, nil)
	if err != nil || tag1 != tagMessage || string(pt1) != "hello" {
		t.Fatalf("pull1: pt=%q tag=%d err=%v", pt1, tag1, err)
	}
	pt2, tag2, err := pullSt.pull(ct2, []byte("ad"))
	if err != nil || tag2 != tagFinal || string(pt2) != "world" {
		t.Fatalf("pull2: pt=%q tag=%d err=%v", pt2, tag2, err)
	}
}

func TestArchiveRoundTripVersionsAndValidation(t *testing.T) {
	payload := make([]byte, 1280*1024) // > 1 MiB to exercise multi-chunk v3 secretstream
	if _, err := rand.Read(payload); err != nil {
		t.Fatal(err)
	}

	for _, tc := range []struct {
		name     string
		version  int
		password string
		compress bool
	}{
		{"plain_gzip", 3, "", true},
		{"plain_tar", 3, "", false},
		{"v2_gzip", 2, "secret-v2", true},
		{"v3_gzip_multichunk", 3, "AAAA-BBBB-CCCC-DDDD", true},
		{"v3_tar_multichunk", 3, "AAAA-BBBB-CCCC-DDDD", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var archiveBuf bytes.Buffer
			aw, err := NewArchiveWriter(&archiveBuf, tc.password, tc.version)
			if err != nil {
				t.Fatal(err)
			}
			meta := []byte(`{"slug":"abc12345","compressed":true}`)
			if err := aw.AddBytes("./backup.json", meta, time.Unix(1700000000, 0)); err != nil {
				t.Fatal(err)
			}
			innerName := "./homeassistant.tar"
			if tc.compress {
				innerName += ".gz"
			}
			itw, err := aw.CreateInnerTar(innerName, tc.compress)
			if err != nil {
				t.Fatal(err)
			}
			if err := itw.Tar().WriteHeader(&tar.Header{
				Format:   tar.FormatPAX,
				Name:     "data/random.bin",
				Mode:     0o600,
				Size:     int64(len(payload)),
				ModTime:  time.Unix(1700000000, 0),
				Typeflag: tar.TypeReg,
			}); err != nil {
				t.Fatal(err)
			}
			if _, err := itw.Tar().Write(payload); err != nil {
				t.Fatal(err)
			}
			if err := itw.Close(); err != nil {
				t.Fatal(err)
			}
			if err := aw.Close(); err != nil {
				t.Fatal(err)
			}

			// Read outer tar and verify backup.json + homeassistant inner tar.
			tr := tar.NewReader(bytes.NewReader(archiveBuf.Bytes()))
			seenMeta := false
			seenInner := false
			for {
				hdr, err := tr.Next()
				if err == io.EOF {
					break
				}
				if err != nil {
					t.Fatal(err)
				}
				switch CleanMemberName(hdr.Name) {
				case "backup.json":
					b, _ := io.ReadAll(tr)
					if !bytes.Equal(b, meta) {
						t.Fatalf("backup.json mismatch: %s", b)
					}
					seenMeta = true
				case "homeassistant.tar", "homeassistant.tar.gz":
					rawMember, err := io.ReadAll(tr)
					if err != nil {
						t.Fatal(err)
					}
					var keyCtx *RootKeyContext
					if tc.password != "" {
						keyCtx = NewRootKeyContext(tc.password)
					}
					if err := ValidateInnerTar(bytes.NewReader(rawMember), hdr.Size, tc.password != "", tc.compress, keyCtx, true); err != nil {
						t.Fatalf("basic validate: %v", err)
					}
					if err := ValidateInnerTar(bytes.NewReader(rawMember), hdr.Size, tc.password != "", tc.compress, keyCtx, false); err != nil {
						t.Fatalf("full validate: %v", err)
					}
					if tc.password != "" {
						wrongCtx := NewRootKeyContext("wrong-password")
						if err := ValidateInnerTar(bytes.NewReader(rawMember), hdr.Size, true, tc.compress, wrongCtx, true); err == nil {
							t.Fatal("expected wrong password error")
						} else if tc.version == 3 && !errors.Is(err, ErrInvalidPassword) {
							t.Fatalf("expected ErrInvalidPassword for v3, got %v", err)
						}
					}
					if tc.password != "" && tc.version == 3 {
						// Flip a ciphertext byte after header and verify full validation detects tampering.
						tampered := slices.Clone(rawMember)
						tampered[len(tampered)-5] ^= 0xff
						if err := ValidateInnerTar(bytes.NewReader(tampered), hdr.Size, true, tc.compress, keyCtx, false); err == nil {
							t.Fatal("expected tamper error")
						}
					}

					itr, closeFn, err := OpenInnerTar(bytes.NewReader(rawMember), hdr.Size, tc.password != "", tc.compress, keyCtx)
					if err != nil {
						t.Fatal(err)
					}
					ih, err := itr.Next()
					if err != nil {
						t.Fatal(err)
					}
					if ih.Name != "data/random.bin" {
						t.Fatalf("inner name %q", ih.Name)
					}
					gotPayload, err := io.ReadAll(itr)
					if err != nil {
						t.Fatal(err)
					}
					if !bytes.Equal(gotPayload, payload) {
						t.Fatal("payload mismatch")
					}
					if err := closeFn(); err != nil {
						t.Fatal(err)
					}
					seenInner = true
				}
			}
			if !seenMeta || !seenInner {
				t.Fatalf("missing members: meta=%v inner=%v", seenMeta, seenInner)
			}
		})
	}
}

func TestAtomicContentsAddSymlinkEmptyDirAndExclude(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "empty_sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(dir, "backups"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "configuration.yaml"), []byte("homeassistant:\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "backups", "old.tar"), []byte("skip"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("configuration.yaml", filepath.Join(dir, "link.yaml")); err != nil {
		t.Fatal(err)
	}

	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	err := AtomicContentsAdd(tw, dir, func(rel string) bool {
		return rel == "data/backups/old.tar"
	}, "data")
	if err != nil {
		t.Fatal(err)
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}

	var names []string
	var linkTarget string
	tr := tar.NewReader(&buf)
	for {
		h, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		names = append(names, h.Name)
		if h.Name == "data/link.yaml" {
			if h.Typeflag != tar.TypeSymlink {
				t.Fatalf("expected symlink typeflag, got %v", h.Typeflag)
			}
			linkTarget = h.Linkname
		}
	}
	if linkTarget != "configuration.yaml" {
		t.Fatalf("link target = %q", linkTarget)
	}
	if !slices.Contains(names, "data/empty_sub") || slices.Contains(names, "data/backups/old.tar") {
		t.Fatalf("unexpected entries: %v", names)
	}
}

func TestPythonSecureTarInterop(t *testing.T) {
	py := filepath.Join("..", "..", "scratch", "venv", "bin", "python")
	if _, err := os.Stat(py); err != nil {
		t.Skip("pinned HA venv not present:", err)
	}

	work := t.TempDir()
	srcDir := filepath.Join(work, "src")
	if err := os.MkdirAll(filepath.Join(srcDir, "nested"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(srcDir, "hello.txt"), []byte("hago-interop-payload"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("hello.txt", filepath.Join(srcDir, "nested", "sym.txt")); err != nil {
		t.Fatal(err)
	}

	// 1) Go writes v3, v2, and plain archives; Python reads & verifies all of them.
	for _, tc := range []struct {
		file string
		ver  int
		pass string
	}{
		{"go_v3.tar", 3, "V3-PASS-ABCD-1234"},
		{"go_v2.tar", 2, "V2-PASS-WXYZ"},
		{"go_plain.tar", 3, ""},
	} {
		outPath := filepath.Join(work, tc.file)
		f, err := os.Create(outPath)
		if err != nil {
			t.Fatal(err)
		}
		aw, err := NewArchiveWriter(f, tc.pass, tc.ver)
		if err != nil {
			t.Fatal(err)
		}
		if err := aw.AddBytes("./backup.json", []byte(`{"slug":"go1","protected":`+map[bool]string{true: "true", false: "false"}[tc.pass != ""]+`}`), time.Now()); err != nil {
			t.Fatal(err)
		}
		itw, err := aw.CreateInnerTar("./homeassistant.tar.gz", true)
		if err != nil {
			t.Fatal(err)
		}
		if err := AtomicContentsAdd(itw.Tar(), srcDir, nil, "data"); err != nil {
			t.Fatal(err)
		}
		if err := itw.Close(); err != nil {
			t.Fatal(err)
		}
		if err := aw.Close(); err != nil {
			t.Fatal(err)
		}
		if err := f.Close(); err != nil {
			t.Fatal(err)
		}
	}

	// Have Python read all 3 Go-created archives AND write Python v3 + v2 + v1(headerless AES?) + plain archives.
	pyScript := `
import io, json, sys, tarfile
from pathlib import Path
from securetar import SecureTarArchive, SecureTarFile, atomic_contents_add

work = Path(sys.argv[1])
src = work / "src"

for fname, pwd in [("go_v3.tar", "V3-PASS-ABCD-1234"), ("go_v2.tar", "V2-PASS-WXYZ"), ("go_plain.tar", None)]:
    p = work / fname
    with SecureTarArchive(p, "r", password=pwd) as st:
        if pwd is not None:
            m = st.tar.getmember("homeassistant.tar.gz")
            assert st.validate_password(m), f"validate_password failed for {fname}"
            with SecureTarArchive(p, "r", password=pwd) as st2:
                assert st2.validate(st2.tar.getmember("homeassistant.tar.gz")), f"validate failed for {fname}"
    with SecureTarArchive(p, "r", password=pwd) as st:
        raw = st.tar.extractfile("homeassistant.tar.gz")
        with SecureTarFile(p, gzip=True, password=pwd, fileobj=raw) as inner:
            entries = {}
            syms = set()
            for member in inner:
                if member.issym():
                    syms.add(member.name)
                elif member.isfile():
                    entries[member.name] = inner.extractfile(member).read()
            assert "data/hello.txt" in entries, entries.keys()
            assert "data/nested/sym.txt" in syms, syms
            assert entries["data/hello.txt"] == b"hago-interop-payload"

for fname, ver, pwd in [("py_v3.tar", 3, "PY-V3-KEY"), ("py_v2.tar", 2, "PY-V2-KEY"), ("py_plain.tar", None, None)]:
    p = work / fname
    with SecureTarArchive(p, "w", create_version=ver, password=pwd) as st:
        b = b'{"slug":"py1"}'
        ti = tarfile.TarInfo(name="./backup.json")
        ti.size = len(b)
        st.tar.addfile(ti, io.BytesIO(b))
        with st.create_tar("./homeassistant.tar.gz", gzip=True) as inner:
            atomic_contents_add(inner, src, lambda _: False, "data")
`
	cmd := exec.Command(py, "-c", pyScript, work)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("python interop failed: %v\n%s", err, out)
	}

	// 2) Go reads all 3 Python-created archives (v3, v2, plain).
	for _, tc := range []struct {
		file string
		pass string
	}{
		{"py_v3.tar", "PY-V3-KEY"},
		{"py_v2.tar", "PY-V2-KEY"},
		{"py_plain.tar", ""},
	} {
		raw, err := os.ReadFile(filepath.Join(work, tc.file))
		if err != nil {
			t.Fatal(err)
		}
		tr := tar.NewReader(bytes.NewReader(raw))
		foundFile := false
		for {
			hdr, err := tr.Next()
			if err == io.EOF {
				break
			}
			if err != nil {
				t.Fatal(err)
			}
			if CleanMemberName(hdr.Name) != "homeassistant.tar.gz" {
				continue
			}
			memberBytes, err := io.ReadAll(tr)
			if err != nil {
				t.Fatal(err)
			}
			var keyCtx *RootKeyContext
			if tc.pass != "" {
				keyCtx = NewRootKeyContext(tc.pass)
				if err := ValidateInnerTar(bytes.NewReader(memberBytes), hdr.Size, true, true, keyCtx, false); err != nil {
					t.Fatalf("%s validate: %v", tc.file, err)
				}
			}
			itr, closeFn, err := OpenInnerTar(bytes.NewReader(memberBytes), hdr.Size, tc.pass != "", true, keyCtx)
			if err != nil {
				t.Fatalf("%s open inner: %v", tc.file, err)
			}
			for {
				ih, err := itr.Next()
				if err == io.EOF {
					break
				}
				if err != nil {
					t.Fatalf("%s iter: %v", tc.file, err)
				}
				if ih.Name == "data/hello.txt" {
					b, _ := io.ReadAll(itr)
					if string(b) != "hago-interop-payload" {
						t.Fatalf("%s hello content: %q", tc.file, b)
					}
					foundFile = true
				}
			}
			if err := closeFn(); err != nil {
				t.Fatal(err)
			}
		}
		if !foundFile {
			t.Fatalf("%s did not extract data/hello.txt", tc.file)
		}
	}
}

func TestV1DecryptAndV3Rekey(t *testing.T) {
	// 1) V1 decryption path via OpenDecryptReader.
	password := "V1-LEGACY-PASS"
	keyCtx := NewRootKeyContext(password)
	salt := []byte("0123456789abcdef")
	rootKey := v2RootKey(password)
	iv := v2IV(rootKey, salt)

	plaintext := []byte("\x1f\x8b\x08legacy securetar v1 payload with padding")
	var body bytes.Buffer
	ew, err := newAESEncryptWriter(&body, rootKey, iv)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ew.Write(plaintext); err != nil {
		t.Fatal(err)
	}
	if err := ew.Close(); err != nil {
		t.Fatal(err)
	}

	// Build v1 header: 16-byte salt (no magic) followed by AES-CBC ciphertext.
	var v1Stream bytes.Buffer
	v1Stream.Write(salt)
	v1Stream.Write(body.Bytes())

	dr, hdr, err := OpenDecryptReader(bytes.NewReader(v1Stream.Bytes()), int64(v1Stream.Len()), keyCtx)
	if err != nil {
		t.Fatalf("OpenDecryptReader v1: %v", err)
	}
	if hdr.Version != 1 {
		t.Fatalf("hdr.Version = %d, want 1", hdr.Version)
	}
	got, err := io.ReadAll(dr)
	if err != nil {
		t.Fatalf("read v1: %v", err)
	}
	if !bytes.Equal(got, plaintext) {
		t.Fatalf("v1 plaintext = %q, want %q", got, plaintext)
	}

	// 2) V3 secretstream tagRekey round-trip + libsodium counter-before-rekey verification.
	var key [V3KeySize]byte
	for i := range key {
		key[i] = byte(i + 1)
	}
	ssHdr, enc, err := newSecretstreamPush(key[:])
	if err != nil {
		t.Fatal(err)
	}
	dec, err := newSecretstreamPull(ssHdr[:], key[:])
	if err != nil {
		t.Fatal(err)
	}

	// Capture state right before a rekey push to verify nonce counter is incremented before rekey().
	c1, err := enc.push([]byte("chunk-before-rekey"), nil, tagRekey)
	if err != nil {
		t.Fatal(err)
	}
	p1, tag1, err := dec.pull(c1, nil)
	if err != nil || tag1 != tagRekey || string(p1) != "chunk-before-rekey" {
		t.Fatalf("pull1: p=%q tag=%d err=%v", p1, tag1, err)
	}
	if binary.LittleEndian.Uint32(enc.nonce[:4]) != 1 {
		t.Fatalf("counter after rekey = %d, want 1", binary.LittleEndian.Uint32(enc.nonce[:4]))
	}
	c2, err := enc.push([]byte("chunk-after-rekey"), nil, tagFinal)
	if err != nil {
		t.Fatal(err)
	}
	p2, tag2, err := dec.pull(c2, nil)
	if err != nil || tag2 != tagFinal || string(p2) != "chunk-after-rekey" {
		t.Fatalf("pull2: p=%q tag=%d err=%v", p2, tag2, err)
	}

	// Verify incrementCounter stores ctr++ in nonce[:4] BEFORE invoking rekey().
	var st1, st2 secretstreamState
	st1.k = key
	binary.LittleEndian.PutUint32(st1.nonce[:4], 5)
	st2 = st1
	st1.incrementCounter(true)
	// Reference libsodium order: store ctr=6, then rekey().
	binary.LittleEndian.PutUint32(st2.nonce[:4], 6)
	st2.rekey()
	if st1.k != st2.k || st1.nonce != st2.nonce {
		t.Fatalf("incrementCounter(true) did not store ctr++ before rekey()")
	}
}
