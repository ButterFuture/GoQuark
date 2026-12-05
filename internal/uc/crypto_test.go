package uc

import (
	"encoding/base64"
	"strings"
	"testing"
)

// Synthetic vectors supplied with the 3.24.0 implementation, recorded from
// the Windows client under Wine. They are not Mac execution evidence.
func TestWSGReferenceVectors(t *testing.T) {
	for _, tc := range []struct{ plain, encrypted string }{
		{"11111111-2222-4333-8444-555555555555", "NekDyv0EoFLFMORKLkubEEt/XywcyNkOYcSKcvU11pVDiFX9CmOhggSvhPZxpYRRxo8="},
		{"A", "NelwjdyfDxx9OZFJF04vfp5D"},
		{"0123456789ABCDEF", "Nek+/0pAzm/rlDN0RY8DdatWzg45hbt4P62rc8mJl+XSBA=="},
		{"0123456789ABCDEFG", "Nek+/0pAzm/rlDN0RY8DdatW0SlNAOa/egyN6QMHjs0jKw=="},
		{"QUARKLIVE-TEST-VECTOR-000000000001", "NemGB6UccUBshV4Mn9poYHt/RSVU5yrL6YpE5AER8izoAUQRCwKth0aQS3U/h40Cozg="},
	} {
		got, err := Encrypt(tc.plain)
		if err != nil || got != tc.encrypted {
			t.Fatalf("encrypt mismatch: %v", err)
		}
		plain, err := Decrypt(tc.encrypted)
		if err != nil || plain != tc.plain {
			t.Fatalf("decrypt mismatch: %v", err)
		}
	}
	for _, tc := range []struct{ input, signature string }{
		{"11111111-2222-4333-8444-555555555555", "35e95b6a5eefbbdb641bd928418ff4f333ea629553c9"},
		{"a=0b=c=falsed=中文 测试e=a+b&c=dh=x=yi=a bqBAvyeFk9uNJfd17", "35e92f7a7771cfe9ba3fb98f338736d8eaf2330b45fe"},
		{"QUARKSYNTHETIC_CLIPBOARD!xxxxxxxx1700000000000", "35e99764704e889cc6551579ccb28e5cff35036ef8e3"},
	} {
		if Sign(tc.input) != tc.signature {
			t.Fatal("signature mismatch")
		}
	}
}

func TestWSGValidation(t *testing.T) {
	for _, plain := range []string{"", "中文 空格+&=", strings.Repeat("z", 4096)} {
		cipher, _ := Encrypt(plain)
		back, err := Decrypt(cipher)
		if err != nil || back != plain {
			t.Fatalf("roundtrip: %v", err)
		}
	}
	for _, bad := range []string{"", "!!!", "AA==", base64.StdEncoding.EncodeToString(make([]byte, 18))} {
		if _, err := Decrypt(bad); err == nil {
			t.Fatal("accepted malformed ciphertext")
		}
	}
	encoded, _ := Encrypt("1234567890123456")
	raw, _ := base64.StdEncoding.DecodeString(encoded)
	// Corrupt the previous CBC block so the final padding byte becomes zero.
	raw[17] ^= 16
	if _, err := Decrypt(base64.StdEncoding.EncodeToString(raw)); err == nil {
		t.Fatal("accepted invalid padding")
	}
}

func TestUTDIDGeneration(t *testing.T) {
	if got := makeUTDID(1762900000, 0x12345678, "11111111-2222-4333-8444-555555555555"); got != "aRO4IBI0VngDAFW2tmO5c8M5" {
		t.Fatalf("UTDID vector mismatch: %s", got)
	}
	if hashCode("café") != 94414350 {
		t.Fatal("hash must use signed UTF-8 bytes")
	}
	a, err := NewUTDID()
	if err != nil {
		t.Fatal(err)
	}
	b, err := NewUTDID()
	if err != nil || a == b || !ValidUTDID(a) || !ValidUTDID(b) {
		t.Fatal("invalid generated identity")
	}
	raw, _ := base64.StdEncoding.DecodeString(a)
	raw[5] ^= 1
	if ValidUTDID(base64.StdEncoding.EncodeToString(raw)) {
		t.Fatal("checksum corruption accepted")
	}
	if ValidUTDID("arbitrary-machine-id-xxxx") {
		t.Fatal("machine id accepted as UTDID")
	}
}
