package store

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"io"
	"os"

	bolt "go.etcd.io/bbolt"
)

const (
	sseMagic      = "FNS1"
	sseIVSize     = 16
	sseTagSize    = 32
	sseHeaderSize = len(sseMagic) + sseIVSize
)

var metaEncryptionMaster = []byte("encryption/master")

// ErrObjectCorrupted indicates an encrypted object failed integrity checks.
var ErrObjectCorrupted = errors.New("encrypted object failed integrity check")

// ErrSSEUnsupported is returned for SSE requests on folder-bound buckets or
// unsupported algorithms.
var ErrSSEUnsupported = errors.New("server-side encryption is not supported here")

// ErrInvalidCustomerKey indicates a missing or malformed SSE-C key.
var ErrInvalidCustomerKey = errors.New("invalid customer-provided encryption key")

// EncryptFileWithCustomerKey encrypts a temp file in place with an SSE-C
// customer key (used for multipart parts at rest).
func (s *Store) EncryptFileWithCustomerKey(path string, key []byte) error {
	if len(key) != 32 {
		return ErrInvalidCustomerKey
	}
	encKey, macKey := sseCCustomerKeys(key)
	return s.encryptFileWithKeys(path, encKey, macKey)
}

func (s *Store) encryptionMaster() ([]byte, error) {
	var key []byte
	err := s.db.Update(func(tx *bolt.Tx) error {
		b := tx.Bucket(bktMeta)
		if raw := b.Get(metaEncryptionMaster); len(raw) == 32 {
			key = append([]byte(nil), raw...)
			return nil
		}
		k := make([]byte, 32)
		if _, err := rand.Read(k); err != nil {
			return err
		}
		key = k
		return b.Put(metaEncryptionMaster, k)
	})
	return key, err
}

func sseKeys(master []byte, keyID string) (encKey, macKey []byte) {
	h1 := hmac.New(sha256.New, master)
	h1.Write([]byte("fnos-oss-sse-encryption"))
	if keyID != "" {
		h1.Write([]byte("|kms|" + keyID))
	}
	encKey = h1.Sum(nil)
	h2 := hmac.New(sha256.New, master)
	h2.Write([]byte("fnos-oss-sse-mac"))
	if keyID != "" {
		h2.Write([]byte("|kms|" + keyID))
	}
	macKey = h2.Sum(nil)
	return encKey, macKey
}

// encryptFile encrypts path in place with AES-256-CTR plus HMAC-SHA256
// (encrypt-then-MAC). Layout: magic(4) | iv(16) | ciphertext | tag(32).
func (s *Store) encryptFile(path, keyID string) error {
	if keyID != "" {
		k, err := s.GetKMSKey(keyID)
		if err != nil {
			return ErrKMSKeyNotFound
		}
		if !k.Enabled {
			return ErrKMSKeyDisabled
		}
	}
	master, err := s.encryptionMaster()
	if err != nil {
		return err
	}
	encKey, macKey := sseKeys(master, keyID)
	return s.encryptFileWithKeys(path, encKey, macKey)
}

// sseCCustomerKeys derives per-object keys from a 32-byte customer-supplied
// key. The customer key is never persisted.
func sseCCustomerKeys(customerKey []byte) (encKey, macKey []byte) {
	h1 := hmac.New(sha256.New, customerKey)
	h1.Write([]byte("fnos-oss-sse-c-encryption"))
	encKey = h1.Sum(nil)
	h2 := hmac.New(sha256.New, customerKey)
	h2.Write([]byte("fnos-oss-sse-c-mac"))
	macKey = h2.Sum(nil)
	return encKey, macKey
}

func (s *Store) encryptFileWithKeys(path string, encKey, macKey []byte) error {
	in, err := os.Open(path)
	if err != nil {
		return err
	}
	defer in.Close()
	tmp, err := s.TempFile()
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	ok := false
	defer func() {
		tmp.Close()
		if !ok {
			_ = os.Remove(tmpName)
		}
	}()
	iv := make([]byte, sseIVSize)
	if _, err := rand.Read(iv); err != nil {
		return err
	}
	block, err := aes.NewCipher(encKey)
	if err != nil {
		return err
	}
	mac := hmac.New(sha256.New, macKey)
	if _, err := tmp.Write([]byte(sseMagic)); err != nil {
		return err
	}
	if _, err := tmp.Write(iv); err != nil {
		return err
	}
	if _, err := mac.Write([]byte(sseMagic)); err != nil {
		return err
	}
	if _, err := mac.Write(iv); err != nil {
		return err
	}
	stream := cipher.NewCTR(block, iv)
	buf := make([]byte, 64*1024)
	for {
		n, rerr := in.Read(buf)
		if n > 0 {
			stream.XORKeyStream(buf[:n], buf[:n])
			if _, werr := tmp.Write(buf[:n]); werr != nil {
				return werr
			}
			if _, werr := mac.Write(buf[:n]); werr != nil {
				return werr
			}
		}
		if rerr == io.EOF {
			break
		}
		if rerr != nil {
			return rerr
		}
	}
	if _, err := tmp.Write(mac.Sum(nil)); err != nil {
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	_ = in.Close()
	if err := os.Rename(tmpName, path); err != nil {
		return err
	}
	ok = true
	return nil
}

// decryptFile decrypts f (whose metadata says SSE=AES256) into a temporary
// file opened and unlinked; callers receive a plaintext *os.File.
func (s *Store) decryptFile(f *os.File, keyID string) (*os.File, error) {
	master, err := s.encryptionMaster()
	if err != nil {
		return nil, err
	}
	encKey, macKey := sseKeys(master, keyID)
	return s.decryptFileWithKeys(f, encKey, macKey)
}

// decryptObjectFile decrypts an object according to its SSE mode. SSE-C
// objects require the caller to present the same customer key again.
func (s *Store) decryptObjectFile(f *os.File, o Object, customerKey []byte) (*os.File, error) {
	if o.SSE == "AES256-C" {
		if len(customerKey) != 32 {
			return nil, ErrInvalidCustomerKey
		}
		encKey, macKey := sseCCustomerKeys(customerKey)
		return s.decryptFileWithKeys(f, encKey, macKey)
	}
	if o.SSE == "aws:kms" && len(o.WrappedKey) > 0 {
		return s.decryptExternal(f, o.SSEKeyID, o.WrappedKey)
	}
	return s.decryptFile(f, o.SSEKeyID)
}

func (s *Store) decryptFileWithKeys(f *os.File, encKey, macKey []byte) (*os.File, error) {
	st, err := f.Stat()
	if err != nil {
		return nil, err
	}
	size := st.Size()
	if size < int64(sseHeaderSize+sseTagSize) {
		return nil, ErrObjectCorrupted
	}
	header := make([]byte, sseHeaderSize)
	if _, err := io.ReadFull(io.NewSectionReader(f, 0, int64(sseHeaderSize)), header); err != nil {
		return nil, err
	}
	if string(header[:len(sseMagic)]) != sseMagic {
		return nil, ErrObjectCorrupted
	}
	cipherLen := size - int64(sseHeaderSize+sseTagSize)
	mac := hmac.New(sha256.New, macKey)
	if _, err := io.Copy(mac, io.NewSectionReader(f, 0, int64(sseHeaderSize)+cipherLen)); err != nil {
		return nil, err
	}
	tag := make([]byte, sseTagSize)
	if _, err := io.ReadFull(io.NewSectionReader(f, int64(sseHeaderSize)+cipherLen, sseTagSize), tag); err != nil {
		return nil, err
	}
	if !hmac.Equal(tag, mac.Sum(nil)) {
		return nil, ErrObjectCorrupted
	}
	block, err := aes.NewCipher(encKey)
	if err != nil {
		return nil, err
	}
	stream := cipher.NewCTR(block, header[len(sseMagic):])
	tmp, err := s.TempFile()
	if err != nil {
		return nil, err
	}
	tmpName := tmp.Name()
	ok := false
	defer func() {
		if !ok {
			tmp.Close()
			_ = os.Remove(tmpName)
		}
	}()
	var off int64 = 0
	buf := make([]byte, 64*1024)
	reader := io.NewSectionReader(f, int64(sseHeaderSize), cipherLen)
	for {
		n, rerr := reader.Read(buf)
		if n > 0 {
			stream.XORKeyStream(buf[:n], buf[:n])
			if _, werr := tmp.Write(buf[:n]); werr != nil {
				return nil, werr
			}
			off += int64(n)
		}
		if rerr == io.EOF {
			break
		}
		if rerr != nil {
			return nil, rerr
		}
	}
	if off != cipherLen {
		return nil, ErrObjectCorrupted
	}
	if _, err := tmp.Seek(0, io.SeekStart); err != nil {
		return nil, err
	}
	// Unlink the temp path while keeping the open file handle: the plaintext
	// disappears automatically when the caller closes it.
	_ = os.Remove(tmpName)
	ok = true
	return tmp, nil
}

// keep binary import used in future shard extensions
var _ = binary.BigEndian
