package sharee2ee

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"testing"
)

func TestGoldenVectorMatchesBrowser(t *testing.T) {
	// Shared vector with frontend/lib/share-e2ee.test.ts:
	// Master key = bytes [0x00..0x1f], salt = bytes [0x10..0x1f]
	const goldenKey = "AAECAwQFBgcICQoLDA0ODxAREhMUFRYXGBkaGxwdHh8"
	const wantSHA256 = "d82a1be3b89d5b2133c3250161685932ad7ca6a5a518b0f352f631e3ccd085a2"

	salt := make([]byte, SaltBytes)
	for i := range salt {
		salt[i] = byte(0x10 + i)
	}
	plain := []byte("hello clyp e2ee!")
	enc, err := NewEncryptReader(bytes.NewReader(plain), FileMeta{
		Name:        "hello.txt",
		ContentType: "text/plain",
		Size:        int64(len(plain)),
	}, goldenKey, salt)
	if err != nil {
		t.Fatalf("NewEncryptReader: %v", err)
	}
	sealed, err := io.ReadAll(enc)
	if err != nil {
		t.Fatalf("ReadAll: %v", err)
	}
	if int64(len(sealed)) != enc.CipherSize() {
		t.Fatalf("len(sealed) = %d, CipherSize = %d", len(sealed), enc.CipherSize())
	}
	if len(sealed) != 115 {
		t.Fatalf("len(sealed) = %d, want 115", len(sealed))
	}
	sum := sha256.Sum256(sealed)
	if got := hex.EncodeToString(sum[:]); got != wantSHA256 {
		t.Fatalf("golden sha256 = %s, want %s (browser/Go CLYPENC1 drift!)", got, wantSHA256)
	}

	var out bytes.Buffer
	meta, err := DecryptStream(bytes.NewReader(sealed), &out, goldenKey, int64(len(sealed)))
	if err != nil {
		t.Fatalf("DecryptStream: %v", err)
	}
	if meta.Name != "hello.txt" || meta.ContentType != "text/plain" || meta.Size != int64(len(plain)) {
		t.Fatalf("unexpected meta: %+v", meta)
	}
	if !bytes.Equal(out.Bytes(), plain) {
		t.Fatalf("plaintext mismatch: %q != %q", out.Bytes(), plain)
	}
}

func TestMultiFrameAndErrors(t *testing.T) {
	key, err := GenerateKey()
	if err != nil {
		t.Fatalf("GenerateKey: %v", err)
	}
	wrongKey, _ := GenerateKey()
	if !IsValidKey(key) || IsValidKey("bad") {
		t.Fatalf("IsValidKey unexpected result")
	}

	plain := make([]byte, FrameBytes*2+12345)
	for i := range plain {
		plain[i] = byte((i*37 + 11) & 0xff)
	}

	enc, err := NewEncryptReader(bytes.NewReader(plain), FileMeta{
		Name:        "archive & notes.tar",
		ContentType: "application/x-tar",
		Size:        int64(len(plain)),
	}, key, nil)
	if err != nil {
		t.Fatalf("NewEncryptReader: %v", err)
	}
	sealed, err := io.ReadAll(enc)
	if err != nil {
		t.Fatalf("ReadAll: %v", err)
	}
	if bytes.Contains(sealed, []byte("archive")) {
		t.Fatalf("filename leaked in ciphertext")
	}

	var out bytes.Buffer
	meta, err := DecryptStream(bytes.NewReader(sealed), &out, key, int64(len(sealed)))
	if err != nil {
		t.Fatalf("DecryptStream: %v", err)
	}
	if meta.Name != "archive & notes.tar" || !bytes.Equal(out.Bytes(), plain) {
		t.Fatalf("round-trip mismatch")
	}

	// Wrong key, missing key, tampered byte, truncated stream.
	if _, err := DecryptStream(bytes.NewReader(sealed), io.Discard, "", int64(len(sealed))); !errors.Is(err, ErrMissingKey) {
		t.Fatalf("want ErrMissingKey, got %v", err)
	}
	if _, err := DecryptStream(bytes.NewReader(sealed), io.Discard, wrongKey, int64(len(sealed))); !errors.Is(err, ErrDecryptFailed) {
		t.Fatalf("want ErrDecryptFailed for wrong key, got %v", err)
	}
	tampered := append([]byte(nil), sealed...)
	tampered[len(tampered)-4] ^= 0x01
	if _, err := DecryptStream(bytes.NewReader(tampered), io.Discard, key, int64(len(tampered))); !errors.Is(err, ErrDecryptFailed) {
		t.Fatalf("want ErrDecryptFailed for tampered ciphertext, got %v", err)
	}
	if _, err := DecryptStream(bytes.NewReader(sealed[:len(sealed)-20]), io.Discard, key, int64(len(sealed))); !errors.Is(err, ErrTruncated) {
		t.Fatalf("want ErrTruncated, got %v", err)
	}

	// Empty file.
	emptyEnc, err := NewEncryptReader(bytes.NewReader(nil), FileMeta{Name: "empty.txt", ContentType: "text/plain", Size: 0}, key, nil)
	if err != nil {
		t.Fatalf("empty NewEncryptReader: %v", err)
	}
	emptySealed, err := io.ReadAll(emptyEnc)
	if err != nil {
		t.Fatalf("empty ReadAll: %v", err)
	}
	var emptyOut bytes.Buffer
	emptyMeta, err := DecryptStream(bytes.NewReader(emptySealed), &emptyOut, key, int64(len(emptySealed)))
	if err != nil || emptyMeta.Size != 0 || emptyOut.Len() != 0 {
		t.Fatalf("empty round-trip failed: meta=%+v err=%v", emptyMeta, err)
	}

	// Text note round-trip.
	sealedNote, err := SealText(key, Note{Name: "Secret", Text: "hunter2"}, nil)
	if err != nil {
		t.Fatalf("SealText: %v", err)
	}
	if !IsEncryptedText(sealedNote) || bytes.Contains([]byte(sealedNote), []byte("hunter2")) {
		t.Fatalf("unexpected sealed note: %q", sealedNote)
	}
	openedNote, err := OpenText(sealedNote, key)
	if err != nil || openedNote.Name != "Secret" || openedNote.Text != "hunter2" {
		t.Fatalf("OpenText mismatch: %+v err=%v", openedNote, err)
	}
	if _, err := OpenText(sealedNote, wrongKey); !errors.Is(err, ErrDecryptFailed) {
		t.Fatalf("want ErrDecryptFailed on wrong note key, got %v", err)
	}
}
