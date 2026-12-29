package wifi

import (
	"bytes"
	stdaes "crypto/aes"
	stdhmac "crypto/hmac"
	"crypto/pbkdf2"
	"crypto/rand"
	stdsha1 "crypto/sha1"
	"encoding/hex"
	"testing"
)

func unhex(s string) []byte {
	b, err := hex.DecodeString(s)
	if err != nil {
		panic(err)
	}
	return b
}

func random(n int) []byte { b := make([]byte, n); rand.Read(b); return b }

func TestAES(t *testing.T) {
	for range 200 {
		key, in := random(16), random(16)
		want := make([]byte, 16)
		c, _ := stdaes.NewCipher(key)
		c.Encrypt(want, in)
		var a aes
		a.init(key)
		b := block(in)
		if a.encrypt(&b); !bytes.Equal(b[:], want) {
			t.Fatal("encrypt")
		}
		if a.decrypt(&b); !bytes.Equal(b[:], in) {
			t.Fatal("decrypt")
		}
	}
}

func TestHMAC(t *testing.T) {
	for n := range 200 {
		key, a, b := random(n), random(n), random(200-n)
		m := stdhmac.New(stdsha1.New, key)
		m.Write(a)
		m.Write(b)
		var h hmac
		h.init(key)
		if got := h.sum(a, b); !bytes.Equal(got[:], m.Sum(nil)) {
			t.Fatal(n)
		}
	}
}

// The example of IEEE 802.11, annex J.4.
func TestKey(t *testing.T) {
	key, ok := NewKey([]byte("password"), []byte("IEEE"))
	if !ok || hex.EncodeToString(key[:]) != "f42c6fc52df0ebef9ebb4b90b38a5f902e83fe1b135a70e23aed762e9710a12e" {
		t.Errorf("%x %v", key, ok)
	}
	want, _ := pbkdf2.Key(stdsha1.New, "a longer pass phrase!", []byte("Café"), 4096, 32)
	if key, _ := NewKey([]byte("a longer pass phrase!"), []byte("Café")); !bytes.Equal(key[:], want) {
		t.Errorf("%x", key)
	}
	for _, bad := range []string{"", "seven77", "pass\x00word", string(make([]byte, 64))} {
		if _, ok := NewKey([]byte(bad), []byte("IEEE")); ok {
			t.Errorf("%q was accepted", bad)
		}
	}
}

// RFC 3394, 4.1.
func TestUnwrap(t *testing.T) {
	var a aes
	a.init(unhex("000102030405060708090a0b0c0d0e0f"))
	b := unhex("1fa68b0a8112b447aef34bd8fb5a7b829d3e862371d2cfe5")
	if !a.unwrap(b) || hex.EncodeToString(b[8:]) != "00112233445566778899aabbccddeeff" {
		t.Errorf("%x", b)
	}
	if a.unwrap(b) {
		t.Error("a changed key was accepted")
	}
}

// The example of IEEE 802.11, annex J.6.4.
func TestCCMP(t *testing.T) {
	header := unhex("0848c32c0fd2e128a57c5030f1844408abaea5b8fcba8033")
	plain := unhex("f8ba1a55d02f85ae967bb62fb6cda8eb7e78a050")
	sealed := unhex("0848c32c0fd2e128a57c5030f1844408abaea5b8fcba8033" + "0ce70020769703b5" +
		"f3d0a2fe9a3dbf2342a643e43246e80c3c04d019" + "7845ce0b16f97623")
	var c ccmp
	c.install(unhex("c97c1f67ce371185514a8a19f2bdd52f"), 0)
	if got := c.open(bytes.Clone(sealed), 24); !bytes.Equal(got, plain) {
		t.Fatalf("open: %x", got)
	}
	if c.open(bytes.Clone(sealed), 24) != nil {
		t.Error("a repeated frame was accepted")
	}
	c.install(c.key[:], 0)
	c.next = 0xb5039776e70c
	frame := append(append(bytes.Clone(header), make([]byte, 8)...), plain...)
	end := len(frame)
	frame = append(frame, make([]byte, 8)...)
	if n := c.seal(frame, 24, end); !bytes.Equal(frame[:n], sealed) {
		t.Errorf("seal: %x", frame[:n])
	}
	for i := range sealed {
		bad := bytes.Clone(sealed)
		bad[i] ^= 1
		c.install(c.key[:], 0)
		// The length of time and the retry flag are not protected.
		if c.open(bad, 24) != nil && i != 2 && i != 3 && i != 26 && i != 23 && i != 27 {
			t.Errorf("a change of byte %d was accepted", i)
		}
	}
}

func BenchmarkCCMP(b *testing.B) {
	var c ccmp
	c.install(make([]byte, 16), 0)
	frame := make([]byte, 1600)
	b.SetBytes(1500)
	for b.Loop() {
		c.seal(frame, 24, 1532)
	}
}
