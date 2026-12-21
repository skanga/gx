package session

import (
	"bytes"
	"encoding/binary"
	"errors"
	"math"
	"testing"
)

func TestRelationshipPageSlots(t *testing.T) {
	var page bytes.Buffer
	page.WriteString("FXRELP01")
	write := func(v any) {
		t.Helper()
		if err := binary.Write(&page, binary.LittleEndian, v); err != nil {
			t.Fatal(err)
		}
	}
	write(uint32(2))
	write(uint64(0))
	write(uint64(5))
	for i := 0; i < 64; i++ {
		id := ""
		if i < 2 {
			id = "kid"
			write(byte(1))
		} else {
			write(byte(0))
		}
		write(uint64(math.MaxUint64))
		write(uint16(len(id)))
		page.WriteString(id)
	}
	h := relationshipHeader{epoch: 5, high: 1}
	got, err := readRelationshipPage(page.Bytes(), h, 0)
	if err != nil || len(got) != 1 || got[0] != "kid" {
		t.Fatalf("children %v, error %v", got, err)
	}
	for _, tc := range []struct {
		name   string
		data   []byte
		h      relationshipHeader
		number uint64
	}{
		{"epoch mismatch", page.Bytes(), relationshipHeader{epoch: 4, high: 1}, 0},
		{"wrong page", page.Bytes(), h, 1},
		{"truncated padding", page.Bytes()[:page.Len()-1], h, 0},
		{"trailing byte", append(bytes.Clone(page.Bytes()), 0), h, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := readRelationshipPage(tc.data, tc.h, tc.number); !errors.Is(err, ErrInvalidSessionFormat) {
				t.Fatalf("got %v", err)
			}
		})
	}
}
