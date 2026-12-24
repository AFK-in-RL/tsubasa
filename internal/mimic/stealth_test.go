// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

package mimic

import (
	"bytes"
	"crypto/rand"
	mrand "math/rand/v2"
	"testing"
)

// TestClientHelloStealthInvariants verifies A1 (independent X25519 key shares),
// X6 (valid Curve25519 GREASE ECH enc with MSB==0), and A2 (spin bit 0).
func TestClientHelloStealthInvariants(t *testing.T) {
	tmpl, err := ChromeQUIC()
	if err != nil {
		t.Fatal(err)
	}
	psk := make([]byte, 32)
	_, _ = rand.Read(psk)
	rng := mrand.New(mrand.NewPCG(1, 2))

	for i := 0; i < 16; i++ {
		_, flight, err := StartHandshake(tmpl, psk, "example.com", ChromeTransportParams(rng), DefaultShape, rng)
		if err != nil {
			t.Fatal(err)
		}
		stream, _, _, smallest, largest, err := openInitialRange(flight, nil, func(s InitialSecrets) InitialKeys { return s.Client })
		if err != nil {
			t.Fatal(err)
		}
		if smallest != 1 || largest < 1 {
			t.Fatalf("unexpected PN range [%d, %d]", smallest, largest)
		}
		ch, _, err := ParseClientHello(stream)
		if err != nil {
			t.Fatal(err)
		}
		hybrid, ok := hybridShareOf(ch)
		if !ok {
			t.Fatal("missing hybrid key share")
		}
		x25519, ok := x25519ShareOf(ch)
		if !ok {
			t.Fatal("missing X25519 key share")
		}
		if bytes.Equal(x25519, hybrid[len(hybrid)-32:]) {
			t.Fatal("A1 regression: standalone X25519 share equals hybrid X25519 tail")
		}
		ech, ok := ch.Extension(ExtEncryptedClientHello)
		if !ok || len(ech) < 40 {
			t.Fatal("missing ECH extension")
		}
		// Outer ECH layout: type(1) + kdf(2) + aead(2) + cfg(1) + encLen(2) + enc(32)
		enc := ech[8:40]
		if enc[31]&0x80 != 0 {
			t.Fatalf("X6 regression: GREASE ECH enc MSB is set (%#02x)", enc[31])
		}
	}

	shaper := NewDataShaper(psk, true)
	pkt := make([]byte, 12+32)
	for i := 0; i < 64; i++ {
		w := shaper.Wrap(pkt)
		if w[0]&0xe0 != 0x40 {
			t.Fatalf("A2 regression: short header byte %#02x has spin bit set or wrong fixed bits", w[0])
		}
	}
}
