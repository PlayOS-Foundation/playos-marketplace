// SPDX-License-Identifier: AGPL-3.0-only

package ed25519stream

import (
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"testing"
)

func TestVerifyStreamMatchesStdlib(t *testing.T) {
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	messages := [][]byte{
		{},
		[]byte("hello ed25519 stream"),
		bytes.Repeat([]byte("playos-"), 100000),
		[]byte("unicode-\u00e9-\u2603"),
	}
	for i, msg := range messages {
		sig := ed25519.Sign(priv, msg)
		if !VerifyStream(pub, sig, bytes.NewReader(msg)) {
			t.Fatalf("message %d: valid signature rejected", i)
		}
		sig2 := append([]byte(nil), sig...)
		sig2[0] ^= 1
		if VerifyStream(pub, sig2, bytes.NewReader(msg)) {
			t.Fatalf("message %d: tampered signature accepted", i)
		}
		if len(msg) > 0 {
			bad := append([]byte(nil), msg...)
			bad[0] ^= 1
			if VerifyStream(pub, sig, bytes.NewReader(bad)) {
				t.Fatalf("message %d: tampered message accepted", i)
			}
		}
		otherPub, _, err := ed25519.GenerateKey(rand.Reader)
		if err != nil {
			t.Fatal(err)
		}
		if VerifyStream(otherPub, sig, bytes.NewReader(msg)) {
			t.Fatalf("message %d: wrong public key accepted", i)
		}
	}
}
