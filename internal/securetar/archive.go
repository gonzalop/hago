package securetar

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"time"
)

// ArchiveWriter writes a Home Assistant SecureTar PAX archive (.tar) containing
// unencrypted metadata files (such as ./backup.json) and zero or more inner
// tarballs (such as ./homeassistant.tar.gz), optionally encrypted with SecureTar
// v2 or v3.
type ArchiveWriter struct {
	tw      *tar.Writer
	version int
	keyCtx  *RootKeyContext
	closed  bool
}

// NewArchiveWriter initializes an archive writer over dst. If password is empty,
// inner tars are written unencrypted. Version 0 defaults to DefaultVersion (3).
func NewArchiveWriter(dst io.Writer, password string, version int) (*ArchiveWriter, error) {
	if version == 0 {
		version = DefaultVersion
	}
	if version != 2 && version != 3 {
		return nil, fmt.Errorf("%w: %d", ErrUnsupportedVersion, version)
	}
	var keyCtx *RootKeyContext
	if password != "" {
		keyCtx = NewRootKeyContext(password)
	}
	return &ArchiveWriter{
		tw:      tar.NewWriter(dst),
		version: version,
		keyCtx:  keyCtx,
	}, nil
}

// AddBytes writes a regular file (for example "./backup.json") directly into the
// outer PAX tar archive.
func (w *ArchiveWriter) AddBytes(name string, data []byte, modTime time.Time) error {
	if w.closed {
		return errors.New("securetar: archive closed")
	}
	if modTime.IsZero() {
		modTime = time.Now()
	}
	hdr := &tar.Header{
		Format:   tar.FormatPAX,
		Name:     name,
		Mode:     0o644,
		Size:     int64(len(data)),
		ModTime:  modTime,
		Typeflag: tar.TypeReg,
	}
	if err := w.tw.WriteHeader(hdr); err != nil {
		return err
	}
	_, err := w.tw.Write(data)
	return err
}

// CreateInnerTar returns a tar writer for an inner archive (e.g.
// "./homeassistant.tar.gz"). Callers must call Close() on the returned
// InnerTarWriter before writing further entries or closing ArchiveWriter.
func (w *ArchiveWriter) CreateInnerTar(name string, compress bool) (*InnerTarWriter, error) {
	if w.closed {
		return nil, errors.New("securetar: archive closed")
	}
	// Match Python securetar.create_tar(Path(name)): normalize leading "./" so
	// HA's tarfile.extractfile("homeassistant.tar.gz") finds the member cleanly.
	name = CleanMemberName(name)
	tmp, err := os.CreateTemp("", "hago-securetar-*.tmp")
	if err != nil {
		return nil, err
	}
	inner := &InnerTarWriter{
		parent:  w,
		name:    name,
		modTime: time.Now(),
		tmp:     tmp,
	}

	var dst io.Writer = tmp
	if w.keyCtx != nil {
		// Reserve space for the SecureTar header; patched on Close once plaintext
		// size is known.
		switch w.version {
		case 2:
			salt := make([]byte, 16)
			if _, err := rand.Read(salt); err != nil {
				_ = inner.abort()
				return nil, err
			}
			inner.cipherInit = salt
			placeholder := make([]byte, HeaderSizeV2)
			if _, err := tmp.Write(placeholder); err != nil {
				_ = inner.abort()
				return nil, err
			}
			rootKey := w.keyCtx.ensureV2Key()
			iv := v2IV(rootKey, salt)
			encW, err := newAESEncryptWriter(tmp, rootKey, iv)
			if err != nil {
				_ = inner.abort()
				return nil, err
			}
			inner.encCloser = encW
			inner.plainCounter = encW
			dst = encW
		case 3:
			if err := w.keyCtx.ensureV3ForWrite(); err != nil {
				_ = inner.abort()
				return nil, err
			}
			var derivSalt [V3SaltSize]byte
			if _, err := rand.Read(derivSalt[:]); err != nil {
				_ = inner.abort()
				return nil, err
			}
			fileKey := blake2bSaltedEmpty(w.keyCtx.v3RootKey[:], derivSalt[:], []byte(v3Person))
			ssHeader, _, err := newSecretstreamPush(fileKey[:])
			if err != nil {
				_ = inner.abort()
				return nil, err
			}
			cipherInit := make([]byte, 0, 104)
			cipherInit = append(cipherInit, w.keyCtx.v3RootSalt[:]...)
			cipherInit = append(cipherInit, w.keyCtx.v3ValidationSalt[:]...)
			cipherInit = append(cipherInit, w.keyCtx.v3ValidationKey[:]...)
			cipherInit = append(cipherInit, derivSalt[:]...)
			cipherInit = append(cipherInit, ssHeader[:]...)
			inner.cipherInit = cipherInit

			placeholder := make([]byte, HeaderSizeV3)
			if _, err := tmp.Write(placeholder); err != nil {
				_ = inner.abort()
				return nil, err
			}
			encW, err := newSecretstreamEncryptWriter(tmp, fileKey[:], ssHeader[:])
			if err != nil {
				_ = inner.abort()
				return nil, err
			}
			inner.encCloser = encW
			inner.plainCounter = encW
			dst = encW
		}
	}

	if compress {
		gw, err := gzip.NewWriterLevel(dst, gzip.DefaultCompression) // level 6, matches Python tarfile
		if err != nil {
			_ = inner.abort()
			return nil, err
		}
		inner.gz = gw
		dst = gw
	}
	inner.tw = tar.NewWriter(dst)
	return inner, nil
}

// ImportTar writes an existing plaintext tar/tar.gz stream r of known
// plaintextSize into the outer archive, encrypting it if password was provided.
func (w *ArchiveWriter) ImportTar(name string, r io.Reader, plaintextSize uint64) error {
	if w.closed {
		return errors.New("securetar: archive closed")
	}
	name = CleanMemberName(name)
	if w.keyCtx == nil {
		hdr := &tar.Header{
			Format:   tar.FormatPAX,
			Name:     name,
			Mode:     0o644,
			Size:     int64(plaintextSize),
			ModTime:  time.Now(),
			Typeflag: tar.TypeReg,
		}
		if err := w.tw.WriteHeader(hdr); err != nil {
			return err
		}
		_, err := io.CopyN(w.tw, r, int64(plaintextSize))
		return err
	}

	tmp, err := os.CreateTemp("", "hago-securetar-imp-*.tmp")
	if err != nil {
		return err
	}
	defer func() {
		name := tmp.Name()
		_ = tmp.Close()
		_ = os.Remove(name)
	}()

	var headerBytes []byte
	var encW interface {
		io.WriteCloser
		PlaintextSize() uint64
	}
	switch w.version {
	case 2:
		salt := make([]byte, 16)
		if _, err := rand.Read(salt); err != nil {
			return err
		}
		hdr := &Header{
			Version:       2,
			PlaintextSize: plaintextSize,
			HasPlainSize:  true,
			CipherInit:    salt,
		}
		if headerBytes, err = hdr.Marshal(); err != nil {
			return err
		}
		rootKey := w.keyCtx.ensureV2Key()
		encW, err = newAESEncryptWriter(tmp, rootKey, v2IV(rootKey, salt))
		if err != nil {
			return err
		}
	case 3:
		if err := w.keyCtx.ensureV3ForWrite(); err != nil {
			return err
		}
		var derivSalt [V3SaltSize]byte
		if _, err := rand.Read(derivSalt[:]); err != nil {
			return err
		}
		fileKey := blake2bSaltedEmpty(w.keyCtx.v3RootKey[:], derivSalt[:], []byte(v3Person))
		ssHeader, _, err := newSecretstreamPush(fileKey[:])
		if err != nil {
			return err
		}
		cipherInit := make([]byte, 0, 104)
		cipherInit = append(cipherInit, w.keyCtx.v3RootSalt[:]...)
		cipherInit = append(cipherInit, w.keyCtx.v3ValidationSalt[:]...)
		cipherInit = append(cipherInit, w.keyCtx.v3ValidationKey[:]...)
		cipherInit = append(cipherInit, derivSalt[:]...)
		cipherInit = append(cipherInit, ssHeader[:]...)
		hdr := &Header{
			Version:       3,
			PlaintextSize: plaintextSize,
			HasPlainSize:  true,
			CipherInit:    cipherInit,
		}
		if headerBytes, err = hdr.Marshal(); err != nil {
			return err
		}
		encW, err = newSecretstreamEncryptWriter(tmp, fileKey[:], ssHeader[:])
		if err != nil {
			return err
		}
	}

	if _, err := tmp.Write(headerBytes); err != nil {
		return err
	}
	if _, err := io.CopyN(encW, r, int64(plaintextSize)); err != nil {
		return err
	}
	if err := encW.Close(); err != nil {
		return err
	}
	totalSize, err := tmp.Seek(0, io.SeekEnd)
	if err != nil {
		return err
	}
	if _, err := tmp.Seek(0, io.SeekStart); err != nil {
		return err
	}
	hdr := &tar.Header{
		Format:   tar.FormatPAX,
		Name:     name,
		Mode:     0o644,
		Size:     totalSize,
		ModTime:  time.Now(),
		Typeflag: tar.TypeReg,
	}
	if err := w.tw.WriteHeader(hdr); err != nil {
		return err
	}
	_, err = io.Copy(w.tw, tmp)
	return err
}

// Close flushes and closes the outer tar writer.
func (w *ArchiveWriter) Close() error {
	if w.closed {
		return nil
	}
	w.closed = true
	return w.tw.Close()
}

// InnerTarWriter writes entries into one inner tar archive inside an ArchiveWriter.
type InnerTarWriter struct {
	parent       *ArchiveWriter
	name         string
	modTime      time.Time
	tmp          *os.File
	tw           *tar.Writer
	gz           *gzip.Writer
	cipherInit   []byte
	encCloser    io.Closer
	plainCounter interface{ PlaintextSize() uint64 }
	closed       bool
}

// Tar returns the underlying *tar.Writer for adding files directly.
func (w *InnerTarWriter) Tar() *tar.Writer { return w.tw }

// Close finalizes the inner tar, gzip, and SecureTar header, then copies the
// entry into the outer PAX tar archive and deletes the temp file.
func (w *InnerTarWriter) Close() error {
	if w.closed {
		return nil
	}
	w.closed = true
	defer func() {
		name := w.tmp.Name()
		_ = w.tmp.Close()
		_ = os.Remove(name)
	}()

	if err := w.tw.Close(); err != nil {
		return err
	}
	if w.gz != nil {
		if err := w.gz.Close(); err != nil {
			return err
		}
	}
	if w.encCloser != nil {
		if err := w.encCloser.Close(); err != nil {
			return err
		}
		hdr := &Header{
			Version:       w.parent.version,
			PlaintextSize: w.plainCounter.PlaintextSize(),
			HasPlainSize:  true,
			CipherInit:    w.cipherInit,
		}
		hb, err := hdr.Marshal()
		if err != nil {
			return err
		}
		if _, err := w.tmp.Seek(0, io.SeekStart); err != nil {
			return err
		}
		if _, err := w.tmp.Write(hb); err != nil {
			return err
		}
	}

	size, err := w.tmp.Seek(0, io.SeekEnd)
	if err != nil {
		return err
	}
	if _, err := w.tmp.Seek(0, io.SeekStart); err != nil {
		return err
	}
	outerHdr := &tar.Header{
		Format:   tar.FormatPAX,
		Name:     w.name,
		Mode:     0o644,
		Size:     size,
		ModTime:  w.modTime,
		Typeflag: tar.TypeReg,
	}
	if err := w.parent.tw.WriteHeader(outerHdr); err != nil {
		return err
	}
	_, err = io.Copy(w.parent.tw, w.tmp)
	return err
}

func (w *InnerTarWriter) abort() error {
	if w.tmp == nil {
		return nil
	}
	name := w.tmp.Name()
	err := w.tmp.Close()
	_ = os.Remove(name)
	w.tmp = nil
	return err
}

// --- Reading & Validation ---

// CleanMemberName normalizes tar member names (e.g. stripping leading "./")
// matching upstream PurePath/os.path.normpath semantics.
func CleanMemberName(name string) string {
	return path.Clean(name)
}

// OpenDecryptReader opens an encrypted SecureTar stream from src (with known
// ciphertext memberSize when available; pass -1 if unknown). It parses the v1/v2/v3
// header, validates credentials/magic, and returns the plaintext stream plus the
// parsed header.
func OpenDecryptReader(src io.Reader, memberSize int64, keyCtx *RootKeyContext) (io.Reader, *Header, error) {
	if keyCtx == nil {
		return nil, nil, ErrInvalidPassword
	}
	hdr, err := ParseHeader(src)
	if err != nil {
		return nil, nil, err
	}
	var boundedBody int64 = -1
	if memberSize >= 0 {
		boundedBody = memberSize - int64(hdr.HeaderSize())
		if boundedBody < 0 {
			return nil, nil, fmt.Errorf("%w: truncated member", ErrRead)
		}
	}

	switch hdr.Version {
	case 1, 2:
		rootKey := keyCtx.ensureV2Key()
		iv := v2IV(rootKey, hdr.CipherInit)
		dr, err := newAESDecryptReader(src, rootKey, iv, boundedBody, boundedBody >= 0)
		if err != nil {
			return nil, nil, err
		}
		// Trigger validation of the first block right away so wrong passwords are
		// surfaced on open, matching Python SecureTarFile.open().
		if err := dr.fill(1); err != nil {
			return nil, nil, err
		}
		return dr, hdr, nil
	case 3:
		if err := keyCtx.ensureV3FromHeader(hdr.CipherInit); err != nil {
			return nil, nil, err
		}
		derivSalt := hdr.CipherInit[64:80]
		ssHeader := hdr.CipherInit[80:104]
		fileKey := blake2bSaltedEmpty(keyCtx.v3RootKey[:], derivSalt, []byte(v3Person))
		dr, err := newSecretstreamDecryptReader(src, fileKey[:], ssHeader, hdr.PlaintextSize)
		if err != nil {
			return nil, nil, err
		}
		return dr, hdr, nil
	default:
		return nil, nil, fmt.Errorf("%w: %d", ErrUnsupportedVersion, hdr.Version)
	}
}

// ErrArchiveTooLarge is returned when a decompressed inner tar exceeds
// MaxInnerTarBytes or MaxInnerTarEntries.
var ErrArchiveTooLarge = errors.New("securetar: archive exceeds size or entry limit")

// MaxInnerTarBytes and MaxInnerTarEntries bound inner tar decompression and
// iteration against decompression bombs. They are vars so tests can lower them.
var (
	MaxInnerTarBytes   int64 = 16 << 30 // 16 GiB
	MaxInnerTarEntries       = 100_000
)

type limitedStreamReader struct {
	r         io.Reader
	remaining int64
}

func (l *limitedStreamReader) Read(p []byte) (int, error) {
	if l.remaining <= 0 {
		// Probe for at least 1 more byte so an archive of exact size succeeds.
		var probe [1]byte
		n, err := l.r.Read(probe[:])
		if n > 0 {
			return 0, ErrArchiveTooLarge
		}
		if err != nil {
			return 0, err
		}
		return 0, nil
	}
	if int64(len(p)) > l.remaining {
		p = p[:l.remaining]
	}
	n, err := l.r.Read(p)
	l.remaining -= int64(n)
	return n, err
}

// ValidateInnerTar checks whether an inner tar member in an outer archive can
// be opened (when basic is true) or fully decrypted and read cleanly (when
// basic is false). If encrypted is false, compressed specifies whether it is gzipped.
func ValidateInnerTar(src io.Reader, memberSize int64, encrypted, compressed bool, keyCtx *RootKeyContext, basic bool) error {
	stream := src
	if encrypted {
		dr, _, err := OpenDecryptReader(src, memberSize, keyCtx)
		if err != nil {
			return err
		}
		stream = dr
		if basic {
			var one [1]byte
			_, err := stream.Read(one[:])
			if err != nil && !errors.Is(err, io.EOF) {
				return err
			}
			return nil
		}
	}

	if compressed {
		gr, err := gzip.NewReader(stream)
		if err != nil {
			return fmt.Errorf("%w: invalid gzip header: %w", ErrRead, err)
		}
		defer func() { _ = gr.Close() }()
		stream = gr
	}
	if MaxInnerTarBytes > 0 {
		stream = &limitedStreamReader{r: stream, remaining: MaxInnerTarBytes}
	}

	tr := tar.NewReader(stream)
	hdr, err := tr.Next()
	if err != nil && !errors.Is(err, io.EOF) {
		if errors.Is(err, ErrArchiveTooLarge) {
			return err
		}
		return fmt.Errorf("%w: invalid inner tar: %w", ErrRead, err)
	}
	if hdr == nil && err == io.EOF {
		return nil
	}
	if basic {
		return nil
	}
	entries := 1
	if MaxInnerTarEntries > 0 && entries > MaxInnerTarEntries {
		return ErrArchiveTooLarge
	}
	if _, err := io.Copy(io.Discard, tr); err != nil {
		return err
	}
	for {
		if _, err := tr.Next(); err != nil {
			if errors.Is(err, io.EOF) {
				break
			}
			return err
		}
		entries++
		if MaxInnerTarEntries > 0 && entries > MaxInnerTarEntries {
			return ErrArchiveTooLarge
		}
		if _, err := io.Copy(io.Discard, tr); err != nil {
			return err
		}
	}
	return nil
}

// OpenInnerTar opens an inner tar member from src, decrypting (if encrypted)
// and decompressing (if compressed), returning a *tar.Reader and a Close func.
func OpenInnerTar(src io.Reader, memberSize int64, encrypted, compressed bool, keyCtx *RootKeyContext) (*tar.Reader, func() error, error) {
	stream := src
	if encrypted {
		dr, _, err := OpenDecryptReader(src, memberSize, keyCtx)
		if err != nil {
			return nil, nil, err
		}
		stream = dr
	}
	var closeFn func() error
	if compressed {
		gr, err := gzip.NewReader(stream)
		if err != nil {
			return nil, nil, fmt.Errorf("%w: invalid gzip: %w", ErrRead, err)
		}
		stream = gr
		closeFn = gr.Close
	} else {
		closeFn = func() error { return nil }
	}
	if MaxInnerTarBytes > 0 {
		stream = &limitedStreamReader{r: stream, remaining: MaxInnerTarBytes}
	}
	return tar.NewReader(stream), closeFn, nil
}

// AtomicContentsAdd walks originDir recursively without dereferencing symlinks
// and writes directories, regular files, and symlinks into tw rooted at
// arcPrefix (typically "data"). Paths for which exclude(relArcPath) returns
// true are skipped.
func AtomicContentsAdd(tw *tar.Writer, originDir string, exclude func(relPath string) bool, arcPrefix string) error {
	if arcPrefix == "" {
		arcPrefix = "."
	}
	if exclude != nil && exclude(path.Clean(arcPrefix)) {
		return nil
	}
	return atomicContentsAdd(tw, originDir, exclude, path.Clean(arcPrefix))
}

func atomicContentsAdd(tw *tar.Writer, diskPath string, exclude func(relPath string) bool, arcPath string) error {
	info, err := os.Lstat(diskPath)
	if err != nil {
		return err
	}
	if err := writeTarEntry(tw, diskPath, info, arcPath); err != nil {
		return err
	}
	if !info.IsDir() || info.Mode()&fs.ModeSymlink != 0 {
		return nil
	}

	entries, err := os.ReadDir(diskPath)
	if err != nil {
		return err
	}
	for _, entry := range entries {
		childDisk := filepath.Join(diskPath, entry.Name())
		childArc := path.Join(arcPath, entry.Name())
		if exclude != nil && exclude(childArc) {
			continue
		}
		childInfo, err := os.Lstat(childDisk)
		if err != nil {
			return err
		}
		if childInfo.IsDir() && childInfo.Mode()&fs.ModeSymlink == 0 {
			if err := atomicContentsAdd(tw, childDisk, exclude, childArc); err != nil {
				return err
			}
			continue
		}
		if err := writeTarEntry(tw, childDisk, childInfo, childArc); err != nil {
			return err
		}
	}
	return nil
}

func writeTarEntry(tw *tar.Writer, diskPath string, info fs.FileInfo, arcPath string) error {
	var linkTarget string
	if info.Mode()&fs.ModeSymlink != 0 {
		var err error
		linkTarget, err = os.Readlink(diskPath)
		if err != nil {
			return err
		}
	}
	hdr, err := tar.FileInfoHeader(info, linkTarget)
	if err != nil {
		return err
	}
	hdr.Format = tar.FormatPAX
	hdr.Name = arcPath
	if info.IsDir() && hdr.Name != "." {
		// Python tarfile omits trailing slash for dirs cleanly in PAX/GNU; Go
		// accepts either, keeping clean relative path matches atomic_contents_add.
		hdr.Name = path.Clean(arcPath)
	}
	if err := tw.WriteHeader(hdr); err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return nil
	}
	f, err := os.Open(diskPath)
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	_, err = io.CopyN(tw, f, info.Size())
	// If a file shrunk slightly mid-read despite lock, ignore EOF? No, CopyN catches
	// short read cleanly; copying exact hdr.Size prevents tar stream corruption.
	if errors.Is(err, io.EOF) && info.Size() == 0 {
		return nil
	}
	return err
}

// PeekProtected inspects raw bytes of a gzip/tar vs SecureTar header.
func PeekProtected(head []byte) bool {
	return len(head) >= len(Magic) && bytes.HasPrefix(head, []byte(Magic))
}
