package uc

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/hmac"
	"crypto/md5"
	"crypto/rand"
	"crypto/sha1"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"strings"
	"time"

	"github.com/google/uuid"
)

// WSG 13801 uses this protocol key, not an account credential. The format is
// BE16(number) followed by AES-CBC/PKCS7 ciphertext. MD5 and SHA-1 are required
// by the PC protocol; these primitives are not for protecting local secrets.
const protocolKey = "C88EAC2B-F07C-4FE2-ABDF-C8F049C46C7B"
const utdidKey = "d6fc3a4a06adbde89223bvefedc24fecde188aaa9161"

func encryptionKey() []byte {
	sum := md5.Sum([]byte(protocolKey))
	return []byte(hex.EncodeToString(sum[:])[:aes.BlockSize])
}

func Encrypt(plain string) (string, error) {
	key := encryptionKey()
	block, err := aes.NewCipher(key)
	if err != nil {
		return "", err
	}
	padding := aes.BlockSize - len(plain)%aes.BlockSize
	buf := make([]byte, len(plain)+padding)
	copy(buf, plain)
	for i := len(plain); i < len(buf); i++ {
		buf[i] = byte(padding)
	}
	out := make([]byte, 2+len(buf))
	binary.BigEndian.PutUint16(out, Number)
	cipher.NewCBCEncrypter(block, key).CryptBlocks(out[2:], buf)
	return base64.StdEncoding.EncodeToString(out), nil
}

// Decrypt rejects malformed envelopes and padding, rather than accepting the
// native binding's ambiguous empty-string result on a padding failure.
func Decrypt(encoded string) (string, error) {
	raw, err := base64.StdEncoding.Strict().DecodeString(strings.TrimSpace(encoded))
	if err != nil || len(raw) < 2+aes.BlockSize || (len(raw)-2)%aes.BlockSize != 0 {
		return "", errors.New("uc: invalid encrypted envelope")
	}
	if binary.BigEndian.Uint16(raw) != Number {
		return "", errors.New("uc: unsupported WSG number")
	}
	key := encryptionKey()
	block, err := aes.NewCipher(key)
	if err != nil {
		return "", err
	}
	plain := make([]byte, len(raw)-2)
	cipher.NewCBCDecrypter(block, key).CryptBlocks(plain, raw[2:])
	n := int(plain[len(plain)-1])
	if n < 1 || n > aes.BlockSize {
		return "", errors.New("uc: invalid ciphertext padding")
	}
	for _, b := range plain[len(plain)-n:] {
		if int(b) != n {
			return "", errors.New("uc: invalid ciphertext padding")
		}
	}
	return string(plain[:len(plain)-n]), nil
}

func Sign(content string) string {
	mac := hmac.New(sha1.New, []byte(protocolKey))
	mac.Write([]byte(content))
	buf := []byte{byte(Number >> 8), byte(Number & 0xff)}
	return hex.EncodeToString(append(buf, mac.Sum(nil)...))
}

// NewUTDID creates a local protocol identifier. It does not read another
// application's Keychain, and is not that application's existing identity.
func NewUTDID() (string, error) {
	id, err := uuid.NewRandom()
	if err != nil {
		return "", err
	}
	var random [4]byte
	if _, err := rand.Read(random[:]); err != nil {
		return "", err
	}
	return makeUTDID(time.Now().Unix(), binary.BigEndian.Uint32(random[:]), strings.ToUpper(id.String())), nil
}

func makeUTDID(unix int64, random uint32, ugdi string) string {
	if random == ^uint32(0) {
		random = 0
	}
	raw := make([]byte, 18)
	binary.BigEndian.PutUint32(raw, uint32(unix))
	binary.BigEndian.PutUint32(raw[4:], random)
	raw[8] = 3
	binary.BigEndian.PutUint32(raw[10:], hashCode(ugdi))
	binary.BigEndian.PutUint32(raw[14:], utdidChecksum(raw[:14]))
	return base64.StdEncoding.EncodeToString(raw)
}

func hashCode(s string) uint32 {
	var h uint32
	for i := 0; i < len(s); i++ {
		h = 31*h + uint32(int32(int8(s[i])))
	}
	return h
}

func utdidChecksum(raw []byte) uint32 {
	mac := hmac.New(sha1.New, []byte(utdidKey))
	mac.Write(raw)
	return hashCode(base64.StdEncoding.EncodeToString(mac.Sum(nil)))
}

func ValidUTDID(encoded string) bool {
	if len(encoded) != 24 {
		return false
	}
	raw, err := base64.StdEncoding.Strict().DecodeString(encoded)
	return err == nil && len(raw) == 18 && raw[8] == 3 && raw[9] == 0 &&
		binary.BigEndian.Uint32(raw[14:]) == utdidChecksum(raw[:14])
}
