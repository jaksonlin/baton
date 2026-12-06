package domain

import (
	"crypto/rand"
	"encoding/binary"
	"time"
)

const crockfordBase32 = "0123456789ABCDEFGHJKMNPQRSTVWXYZ"

// NewULID returns a 26-character lexicographically sortable ULID for the current UTC time.
func NewULID() string {
	return NewULIDAt(time.Now().UTC())
}

// NewULIDAt returns a 26-character ULID encoded with Crockford Base32 at time t.
func NewULIDAt(t time.Time) string {
	var b [16]byte
	ms := uint64(t.UTC().UnixMilli())
	var tsBuf [8]byte
	binary.BigEndian.PutUint64(tsBuf[:], ms)
	copy(b[0:6], tsBuf[2:8])
	if _, err := rand.Read(b[6:16]); err != nil {
		panic("domain: crypto/rand failed: " + err.Error())
	}

	var out [26]byte
	// Timestamp (48 bits -> 10 chars)
	out[0] = crockfordBase32[(b[0]&0xE0)>>5]
	out[1] = crockfordBase32[b[0]&0x1F]
	out[2] = crockfordBase32[(b[1]&0xF8)>>3]
	out[3] = crockfordBase32[((b[1]&0x07)<<2)|((b[2]&0xC0)>>6)]
	out[4] = crockfordBase32[(b[2]&0x3E)>>1]
	out[5] = crockfordBase32[((b[2]&0x01)<<4)|((b[3]&0xF0)>>4)]
	out[6] = crockfordBase32[((b[3]&0x0F)<<1)|((b[4]&0x80)>>7)]
	out[7] = crockfordBase32[(b[4]&0x7C)>>2]
	out[8] = crockfordBase32[((b[4]&0x03)<<3)|((b[5]&0xE0)>>5)]
	out[9] = crockfordBase32[b[5]&0x1F]

	// Randomness (80 bits -> 16 chars)
	encode5Bytes(&out, 10, b[6:11])
	encode5Bytes(&out, 18, b[11:16])
	return string(out[:])
}

func encode5Bytes(out *[26]byte, offset int, src []byte) {
	out[offset+0] = crockfordBase32[(src[0]&0xF8)>>3]
	out[offset+1] = crockfordBase32[((src[0]&0x07)<<2)|((src[1]&0xC0)>>6)]
	out[offset+2] = crockfordBase32[(src[1]&0x3E)>>1]
	out[offset+3] = crockfordBase32[((src[1]&0x01)<<4)|((src[2]&0xF0)>>4)]
	out[offset+4] = crockfordBase32[((src[2]&0x0F)<<1)|((src[3]&0x80)>>7)]
	out[offset+5] = crockfordBase32[(src[3]&0x7C)>>2]
	out[offset+6] = crockfordBase32[((src[3]&0x03)<<3)|((src[4]&0xE0)>>5)]
	out[offset+7] = crockfordBase32[src[4]&0x1F]
}
