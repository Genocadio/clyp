// Package sharee2ee implements Clyp's zero-knowledge client-side Link Share
// encryption format ("CLYPENC1"), wire-compatible with frontend/lib/share-e2ee.ts.
//
// Binary file container ("CLYPENC1"):
//   - 8 bytes: ASCII magic "CLYPENC1"
//   - 16 bytes: random per-file HKDF salt
//   - 2 bytes (uint16 BE): ciphertext length of metadata frame 0
//   - Frame 0: AES-256-GCM sealed JSON {"n":name,"t":contentType,"s":plainSize}
//              (nonce = 0, AAD = frame 0 || plainSize)
//   - Frames 1..N: 64 KiB plaintext chunks sealed with AES-256-GCM
//                  (nonce = frame index, AAD = frame index || plainSize)
//
// Text note container:
//   "CLYPENC1." + base64url(16-byte salt || AES-256-GCM(JSON {"name":...,"text":...}))
package sharee2ee

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"crypto/hkdf"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
)

const (
	MagicText         = "CLYPENC1"
	TextPrefix        = MagicText + "."
	SaltBytes         = 16
	HeaderPrefixBytes = len(MagicText) + SaltBytes + 2
	TagBytes          = 16
	FrameBytes        = 64 * 1024
	CipherFrameBytes  = FrameBytes + TagBytes

	fileHKDFInfo = "clyp-share-e2ee-v1|file"
	textHKDFInfo = "clyp-share-e2ee-v1|text"
)

var (
	ErrMissingKey    = errors.New("sharee2ee: missing decryption key (#k=...)")
	ErrInvalidKey    = errors.New("sharee2ee: invalid decryption key")
	ErrNotEncrypted  = errors.New("sharee2ee: payload is not CLYPENC1 encrypted")
	ErrDecryptFailed = errors.New("sharee2ee: decryption or integrity check failed")
	ErrTruncated     = errors.New("sharee2ee: encrypted payload is truncated")
)

// FileMeta is the authenticated metadata stored in Frame 0.
type FileMeta struct {
	Name        string `json:"n"`
	ContentType string `json:"t"`
	Size        int64  `json:"s"`
}

// Note is an encrypted text note payload.
type Note struct {
	Name string `json:"name"`
	Text string `json:"text"`
}

// GenerateKey generates a random 256-bit key encoded as 43 base64url characters.
func GenerateKey() (string, error) {
	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(raw), nil
}

// IsValidKey reports whether s is a valid 32-byte base64url key (43 chars).
func IsValidKey(s string) bool {
	if len(s) != 43 {
		return false
	}
	raw, err := base64.RawURLEncoding.DecodeString(s)
	return err == nil && len(raw) == 32
}

// IsEncryptedBytes reports whether b begins with the CLYPENC1 magic prefix.
func IsEncryptedBytes(b []byte) bool {
	return len(b) >= len(MagicText) && string(b[:len(MagicText)]) == MagicText
}

// IsEncryptedText reports whether s begins with "CLYPENC1.".
func IsEncryptedText(s string) bool {
	return strings.HasPrefix(s, TextPrefix)
}

// ObfuscatedUploadName generates a server-facing placeholder name like sealed-1-a1b2c3d4.clyp.
func ObfuscatedUploadName(index int) string {
	var tag [4]byte
	_, _ = rand.Read(tag[:])
	return fmt.Sprintf("sealed-%d-%x.clyp", index+1, tag)
}

func deriveAEAD(shareKey string, salt []byte, info string) (cipher.AEAD, error) {
	if shareKey == "" {
		return nil, ErrMissingKey
	}
	if !IsValidKey(shareKey) {
		return nil, ErrInvalidKey
	}
	master, err := base64.RawURLEncoding.DecodeString(shareKey)
	if err != nil || len(master) != 32 {
		return nil, ErrInvalidKey
	}
	keyBytes, err := hkdf.Key(sha256.New, master, salt, info, 32)
	if err != nil {
		return nil, err
	}
	block, err := aes.NewCipher(keyBytes)
	if err != nil {
		return nil, err
	}
	return cipher.NewGCM(block)
}

func frameNonce(index uint64) [12]byte {
	var nonce [12]byte
	binary.BigEndian.PutUint64(nonce[4:], index)
	return nonce
}

func frameAAD(index uint64, plainSize int64) [16]byte {
	var aad [16]byte
	binary.BigEndian.PutUint64(aad[0:8], index)
	binary.BigEndian.PutUint64(aad[8:16], uint64(plainSize))
	return aad
}

func marshalNoEscape(v any) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	// Trim trailing newline added by json.Encoder.Encode.
	out := buf.Bytes()
	if len(out) > 0 && out[len(out)-1] == '\n' {
		out = out[:len(out)-1]
	}
	return out, nil
}

func bodyCipherSize(plainSize int64) int64 {
	if plainSize <= 0 {
		return 0
	}
	frames := (plainSize + FrameBytes - 1) / FrameBytes
	return plainSize + frames*TagBytes
}

func plainSizeFromBodyCipher(bodyLen int64) (int64, error) {
	if bodyLen < 0 {
		return 0, ErrTruncated
	}
	fullFrames := bodyLen / CipherFrameBytes
	rem := bodyLen % CipherFrameBytes
	if rem > 0 && rem <= TagBytes {
		return 0, ErrTruncated
	}
	plain := fullFrames * FrameBytes
	if rem > 0 {
		plain += rem - TagBytes
	}
	return plain, nil
}

// EncryptReader streams a plaintext io.Reader as a valid CLYPENC1 ciphertext
// stream without buffering the whole file in memory.
type EncryptReader struct {
	src         io.Reader
	aead        cipher.AEAD
	plainSize   int64
	plainRead   int64
	totalSize   int64
	frameIndex  uint64
	pending     []byte
	plainBuf    []byte
	eof         bool
}

// NewEncryptReader prepares a streaming CLYPENC1 encryptor. Pass nil salt to
// generate a fresh random 16-byte salt.
func NewEncryptReader(src io.Reader, meta FileMeta, shareKey string, explicitSalt []byte) (*EncryptReader, error) {
	if meta.Size < 0 {
		return nil, errors.New("sharee2ee: negative file size")
	}
	if meta.Name == "" {
		meta.Name = "file"
	}
	if meta.ContentType == "" {
		meta.ContentType = "application/octet-stream"
	}
	salt := make([]byte, SaltBytes)
	if len(explicitSalt) > 0 {
		if len(explicitSalt) != SaltBytes {
			return nil, errors.New("sharee2ee: salt must be 16 bytes")
		}
		copy(salt, explicitSalt)
	} else if _, err := rand.Read(salt); err != nil {
		return nil, err
	}

	aead, err := deriveAEAD(shareKey, salt, fileHKDFInfo)
	if err != nil {
		return nil, err
	}
	metaPlain, err := marshalNoEscape(meta)
	if err != nil {
		return nil, err
	}
	nonce := frameNonce(0)
	aad := frameAAD(0, meta.Size)
	metaCipher := aead.Seal(nil, nonce[:], metaPlain, aad[:])
	if len(metaCipher) > 0xffff {
		return nil, errors.New("sharee2ee: metadata too large")
	}

	header := make([]byte, HeaderPrefixBytes+len(metaCipher))
	copy(header[0:], MagicText)
	copy(header[len(MagicText):], salt)
	binary.BigEndian.PutUint16(header[len(MagicText)+SaltBytes:], uint16(len(metaCipher)))
	copy(header[HeaderPrefixBytes:], metaCipher)

	return &EncryptReader{
		src:        src,
		aead:       aead,
		plainSize:  meta.Size,
		totalSize:  int64(len(header)) + bodyCipherSize(meta.Size),
		frameIndex: 1,
		pending:    header,
		plainBuf:   make([]byte, FrameBytes),
	}, nil
}

// CipherSize returns the exact ciphertext byte length of the CLYPENC1 stream.
func (e *EncryptReader) CipherSize() int64 {
	return e.totalSize
}

func (e *EncryptReader) Read(p []byte) (int, error) {
	for len(e.pending) == 0 {
		if e.eof {
			return 0, io.EOF
		}
		remaining := e.plainSize - e.plainRead
		if remaining == 0 {
			e.eof = true
			return 0, io.EOF
		}
		want := int(min(int64(FrameBytes), remaining))
		n, err := io.ReadFull(e.src, e.plainBuf[:want])
		if err != nil {
			if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
				return 0, fmt.Errorf("sharee2ee: source ended early after %d of %d bytes", e.plainRead+int64(n), e.plainSize)
			}
			return 0, err
		}
		e.plainRead += int64(n)
		nonce := frameNonce(e.frameIndex)
		aad := frameAAD(e.frameIndex, e.plainSize)
		e.pending = e.aead.Seal(nil, nonce[:], e.plainBuf[:n], aad[:])
		e.frameIndex++
	}

	copied := copy(p, e.pending)
	e.pending = e.pending[copied:]
	return copied, nil
}

// DecryptStream reads a CLYPENC1 stream of known totalCipherSize, authenticates
// Frame 0 metadata, streams decrypted plaintext frames to dst, and verifies EOF.
func DecryptStream(src io.Reader, dst io.Writer, shareKey string, totalCipherSize int64) (FileMeta, error) {
	if totalCipherSize < int64(HeaderPrefixBytes) {
		return FileMeta{}, ErrTruncated
	}
	var prefix [HeaderPrefixBytes]byte
	if _, err := io.ReadFull(src, prefix[:]); err != nil {
		return FileMeta{}, ErrTruncated
	}
	if !IsEncryptedBytes(prefix[:]) {
		return FileMeta{}, ErrNotEncrypted
	}
	salt := prefix[len(MagicText) : len(MagicText)+SaltBytes]
	metaLen := int(binary.BigEndian.Uint16(prefix[len(MagicText)+SaltBytes:]))
	bodyStart := int64(HeaderPrefixBytes + metaLen)
	if metaLen <= TagBytes || bodyStart > totalCipherSize {
		return FileMeta{}, ErrDecryptFailed
	}

	derivedPlainSize, err := plainSizeFromBodyCipher(totalCipherSize - bodyStart)
	if err != nil {
		return FileMeta{}, err
	}

	aead, err := deriveAEAD(shareKey, salt, fileHKDFInfo)
	if err != nil {
		return FileMeta{}, err
	}

	metaCipher := make([]byte, metaLen)
	if _, err := io.ReadFull(src, metaCipher); err != nil {
		return FileMeta{}, ErrTruncated
	}
	nonce0 := frameNonce(0)
	aad0 := frameAAD(0, derivedPlainSize)
	metaRaw, err := aead.Open(nil, nonce0[:], metaCipher, aad0[:])
	if err != nil {
		return FileMeta{}, ErrDecryptFailed
	}
	var meta FileMeta
	if err := json.Unmarshal(metaRaw, &meta); err != nil || meta.Size != derivedPlainSize {
		return FileMeta{}, ErrDecryptFailed
	}
	if meta.Name == "" {
		meta.Name = "file"
	}
	if meta.ContentType == "" {
		meta.ContentType = "application/octet-stream"
	}

	totalFrames := (derivedPlainSize + FrameBytes - 1) / FrameBytes
	cipherBuf := make([]byte, CipherFrameBytes)
	plainBuf := make([]byte, 0, FrameBytes)
	for frame := int64(0); frame < totalFrames; frame++ {
		plainChunkLen := int64(FrameBytes)
		if frame == totalFrames-1 {
			plainChunkLen = derivedPlainSize - frame*FrameBytes
		}
		cipherLen := int(plainChunkLen + TagBytes)
		if _, err := io.ReadFull(src, cipherBuf[:cipherLen]); err != nil {
			return FileMeta{}, ErrTruncated
		}
		idx := uint64(frame + 1)
		nonce := frameNonce(idx)
		aad := frameAAD(idx, derivedPlainSize)
		plain, err := aead.Open(plainBuf[:0], nonce[:], cipherBuf[:cipherLen], aad[:])
		if err != nil {
			return FileMeta{}, ErrDecryptFailed
		}
		if _, err := dst.Write(plain); err != nil {
			return FileMeta{}, err
		}
	}

	// Ensure no unexpected trailing bytes remain.
	var trailing [1]byte
	if n, err := src.Read(trailing[:]); n > 0 || (err != nil && !errors.Is(err, io.EOF)) {
		return FileMeta{}, ErrDecryptFailed
	}
	return meta, nil
}

// SealText encrypts a Note into a "CLYPENC1.<base64url>" string.
func SealText(shareKey string, note Note, explicitSalt []byte) (string, error) {
	salt := make([]byte, SaltBytes)
	if len(explicitSalt) > 0 {
		if len(explicitSalt) != SaltBytes {
			return "", errors.New("sharee2ee: salt must be 16 bytes")
		}
		copy(salt, explicitSalt)
	} else if _, err := rand.Read(salt); err != nil {
		return "", err
	}
	aead, err := deriveAEAD(shareKey, salt, textHKDFInfo)
	if err != nil {
		return "", err
	}
	plain, err := marshalNoEscape(note)
	if err != nil {
		return "", err
	}
	nonce := frameNonce(0)
	cipherBytes := aead.Seal(nil, nonce[:], plain, []byte("text"))
	combined := make([]byte, SaltBytes+len(cipherBytes))
	copy(combined[0:], salt)
	copy(combined[SaltBytes:], cipherBytes)
	return TextPrefix + base64.RawURLEncoding.EncodeToString(combined), nil
}

// OpenText decrypts a "CLYPENC1.<base64url>" text note string.
func OpenText(raw, shareKey string) (Note, error) {
	if !IsEncryptedText(raw) {
		return Note{}, ErrNotEncrypted
	}
	if shareKey == "" {
		return Note{}, ErrMissingKey
	}
	combined, err := base64.RawURLEncoding.DecodeString(strings.TrimPrefix(raw, TextPrefix))
	if err != nil {
		return Note{}, ErrDecryptFailed
	}
	if len(combined) <= SaltBytes+TagBytes {
		return Note{}, ErrTruncated
	}
	salt := combined[:SaltBytes]
	cipherBytes := combined[SaltBytes:]
	aead, err := deriveAEAD(shareKey, salt, textHKDFInfo)
	if err != nil {
		return Note{}, err
	}
	nonce := frameNonce(0)
	plain, err := aead.Open(nil, nonce[:], cipherBytes, []byte("text"))
	if err != nil {
		return Note{}, ErrDecryptFailed
	}
	var note Note
	if err := json.Unmarshal(plain, &note); err != nil {
		return Note{}, ErrDecryptFailed
	}
	return note, nil
}
